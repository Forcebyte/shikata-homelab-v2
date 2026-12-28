package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---- Minecraft server-list ping ----

func writeVarint(value int32) []byte {
	v := uint32(value)
	var out []byte
	for {
		b := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			return append(out, b)
		}
	}
}

func readVarint(r io.Reader) (int, error) {
	result, shift := 0, 0
	buf := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, buf); err != nil {
			return 0, err
		}
		result |= int(buf[0]&0x7F) << shift
		if buf[0]&0x80 == 0 {
			return result, nil
		}
		shift += 7
		if shift >= 35 {
			return 0, errors.New("varint too long")
		}
	}
}

func mcPing(host string, port int) (map[string]any, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	addr := []byte(host)
	payload := writeVarint(0)
	payload = append(payload, writeVarint(-1)...)
	payload = append(payload, writeVarint(int32(len(addr)))...)
	payload = append(payload, addr...)
	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], uint16(port))
	payload = append(payload, portBuf[:]...)
	payload = append(payload, writeVarint(1)...)
	if _, err := conn.Write(append(writeVarint(int32(len(payload))), payload...)); err != nil {
		return nil, err
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return nil, err
	}
	if _, err := readVarint(conn); err != nil { // response length
		return nil, err
	}
	if _, err := readVarint(conn); err != nil { // packet id
		return nil, err
	}
	jlen, err := readVarint(conn)
	if err != nil {
		return nil, err
	}
	data := make([]byte, jlen)
	if _, err := io.ReadFull(conn, data); err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ---- RCON (Source protocol) ----

func rconCommand(host string, port int, password, command string) (string, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	makePacket := func(rid, ptype int32, payload string) []byte {
		body := make([]byte, 8, 8+len(payload)+2)
		binary.LittleEndian.PutUint32(body[0:], uint32(rid))
		binary.LittleEndian.PutUint32(body[4:], uint32(ptype))
		body = append(body, payload...)
		body = append(body, 0, 0)
		out := make([]byte, 4, 4+len(body))
		binary.LittleEndian.PutUint32(out, uint32(len(body)))
		return append(out, body...)
	}
	readPacket := func() (int32, string, error) {
		var lenBuf [4]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return 0, "", err
		}
		length := int(int32(binary.LittleEndian.Uint32(lenBuf[:])))
		if length < 8 || length > 1<<20 {
			return 0, "", errors.New("bad packet length")
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(conn, body); err != nil {
			return 0, "", err
		}
		rid := int32(binary.LittleEndian.Uint32(body[0:]))
		return rid, string(body[8 : length-2]), nil
	}
	if _, err := conn.Write(makePacket(1, 3, password)); err != nil {
		return "", err
	}
	rid, _, err := readPacket()
	if err != nil {
		return "", err
	}
	if rid == -1 {
		return "", errors.New("RCON auth failed")
	}
	if _, err := conn.Write(makePacket(2, 2, command)); err != nil {
		return "", err
	}
	// Replies arrive as several packets; read until 1s timeout.
	var out strings.Builder
	for {
		conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		rid, payload, err := readPacket()
		if err != nil {
			break
		}
		if rid == 2 {
			out.WriteString(payload)
		}
	}
	return out.String(), nil
}

type tpsEntry struct{ tickMs, tps float64 }

var (
	tpsRe = regexp.MustCompile(`Mean tick time:\s*([0-9.]+)\s*ms\.\s*Mean TPS:\s*([0-9.]+)`)
	dimRe = regexp.MustCompile(`^(-?\d+)\s*:`)
)

func parseTPS(text string) (*tpsEntry, map[int]tpsEntry) {
	var overall *tpsEntry
	dims := map[int]tpsEntry{}
	for _, chunk := range strings.Split(text, "Dim ") {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		m := tpsRe.FindStringSubmatch(chunk)
		if m == nil {
			continue
		}
		tick, _ := strconv.ParseFloat(m[1], 64)
		tps, _ := strconv.ParseFloat(m[2], 64)
		entry := tpsEntry{tick, tps}
		if strings.HasPrefix(chunk, "Overall") {
			e := entry
			overall = &e
			continue
		}
		if dm := dimRe.FindStringSubmatch(chunk); dm != nil {
			id, _ := strconv.Atoi(dm[1])
			dims[id] = entry
		}
	}
	if overall == nil {
		if idx := strings.Index(text, "Overall"); idx >= 0 {
			if m := tpsRe.FindStringSubmatch(text[idx:]); m != nil {
				tick, _ := strconv.ParseFloat(m[1], 64)
				tps, _ := strconv.ParseFloat(m[2], 64)
				overall = &tpsEntry{tick, tps}
			}
		}
	}
	return overall, dims
}

// ---- Kubernetes API (in-cluster ServiceAccount) ----

var k8sClient *http.Client

func k8sRequest(path string, timeout time.Duration) ([]byte, error) {
	token, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
	if err != nil {
		return nil, err
	}
	if k8sClient == nil {
		ca, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(ca)
		k8sClient = &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		}}
	}
	client := *k8sClient
	client.Timeout = timeout
	req, err := http.NewRequest("GET", "https://kubernetes.default.svc"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("k8s %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func k8sGet(path string) map[string]any {
	data, err := k8sRequest(path, 5*time.Second)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

func k8sGetText(path string) string {
	data, err := k8sRequest(path, 10*time.Second)
	if err != nil {
		return ""
	}
	return string(data)
}

func parseCPUMillis(s string) *int64 {
	if s == "" {
		return nil
	}
	switch {
	case strings.HasSuffix(s, "n"):
		v, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
		if err != nil {
			return nil
		}
		return i64p(v / 1_000_000)
	case strings.HasSuffix(s, "u"):
		v, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
		if err != nil {
			return nil
		}
		return i64p(v / 1_000)
	case strings.HasSuffix(s, "m"):
		v, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
		if err != nil {
			return nil
		}
		return i64p(v)
	default:
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		return i64p(int64(v * 1000))
	}
}

func parseMemMiB(s string) *int64 {
	if s == "" {
		return nil
	}
	mult := []struct {
		suffix string
		factor float64
	}{
		{"Ki", 1.0 / 1024}, {"Mi", 1}, {"Gi", 1024}, {"Ti", 1024 * 1024},
		{"K", 1000.0 / 1048576}, {"M", 1000000.0 / 1048576}, {"G", 1000000000.0 / 1048576},
	}
	for _, m := range mult {
		if strings.HasSuffix(s, m.suffix) {
			v, err := strconv.ParseFloat(s[:len(s)-len(m.suffix)], 64)
			if err != nil {
				return nil
			}
			return i64p(int64(v * m.factor))
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return i64p(int64(v / 1048576))
}

// ---- Activity feed ----

var logLineRe = regexp.MustCompile(`^\[(\d{2}):(\d{2}):(\d{2})\] \[Server thread/INFO\]: (.*)$`)

var eventPatterns = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"join", regexp.MustCompile(`^(\w+) joined the game$`)},
	{"leave", regexp.MustCompile(`^(\w+) left the game$`)},
	{"chat", regexp.MustCompile(`^<(\w+)> (.*)$`)},
	{"achievement", regexp.MustCompile(`^(\w+) has just earned the achievement \[(.*)\]$`)},
	{"death", regexp.MustCompile(`^(\w+) (was slain|was shot|was killed|was blown up|was squashed|was pricked|was impaled|was fireballed|was burnt|was struck|fell|drowned|burned|went up in flames|tried to swim in lava|hit the ground|suffocated|starved|withered|died|blew up|was killed by magic|walked into|was electrocuted|froze|was frozen|was vaporized|disintegrated|was obliterated)(.*)$`)},
}

func parseLogEvents(text string, now int64) []event {
	var events []event
	t := time.Unix(now, 0).UTC()
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix()
	for _, line := range strings.Split(text, "\n") {
		m := logLineRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		hh, _ := strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		ss, _ := strconv.Atoi(m[3])
		msg := m[4]
		for _, ep := range eventPatterns {
			if em := ep.re.FindStringSubmatch(msg); em != nil {
				ts := today + int64(hh*3600+mm*60+ss)
				if ts > now+300 {
					ts -= 86400
				}
				events = append(events, event{T: ts, Kind: ep.kind, Player: em[1], Text: msg})
				break
			}
		}
	}
	return events
}

var _ = math.Sqrt
