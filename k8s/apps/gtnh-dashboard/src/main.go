// GTNH server dashboard — Go port of the original Python app.py.
//
// Polls the GTNH Minecraft server via server-list ping and RCON (forge tps),
// the Kubernetes Metrics API for server pod CPU/memory, the Kubernetes API
// for pod logs (activity feed) and the gregtech Deployment, and the world
// save files (read-only) for BetterQuesting progress, vanilla stats,
// positions and VisualProspecting veins. Serves HTML on :8080, JSON at
// /api/status and /api/veins. Standard library only.
package main

import (
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var htmlPage string

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

var (
	mcHost       = envOr("MC_HOST", "gregtech.gregtech.svc.cluster.local")
	mcPort       = envInt("MC_PORT", 25567)
	rconHost     = envOr("RCON_HOST", "gregtech.gregtech.svc.cluster.local")
	rconPort     = envInt("RCON_PORT", 25575)
	rconPassword = os.Getenv("RCON_PASSWORD")
	pollInterval = envInt("POLL_INTERVAL", 30)
	stateFile    = envOr("STATE_FILE", "/data/state.json")
	httpPort     = envInt("HTTP_PORT", 8080)
	tlsCertFile  = os.Getenv("TLS_CERT_FILE")
	tlsKeyFile   = os.Getenv("TLS_KEY_FILE")
	worldDir     = envOr("WORLD_DIR", "/world-data/World")
	worldRefresh = envInt("WORLD_REFRESH", 300)
)

const (
	maxSamples   = 20160 // 7 days of 30s samples
	chartSamples = 240
	maxEvents    = 60
)

var dimNames = map[int]string{
	0: "Overworld", -1: "Nether", 1: "The End", 7: "Twilight Forest",
	28: "Moon", 29: "Mars", 30: "Asteroids",
}

func dimName(id int) string {
	if n, ok := dimNames[id]; ok {
		return n
	}
	return fmt.Sprintf("Dim %d", id)
}

// round like Python round(x, n) (banker's rounding differences are invisible here)
func roundN(x float64, n int) float64 {
	p := 1.0
	for i := 0; i < n; i++ {
		p *= 10
	}
	return float64(int64(x*p+0.5)) / p
}

// ---- Dashboard state ----

type sample struct {
	T        int64    `json:"t"`
	Online   bool     `json:"online"`
	Players  int      `json:"players"`
	TPS      *float64 `json:"tps"`
	TickMs   *float64 `json:"tick_ms"`
	Dim0Tick *float64 `json:"dim0_tick"`
	CPUM     *int64   `json:"cpu_m"`
	MemMiB   *int64   `json:"mem_mib"`
}

type event struct {
	T      int64  `json:"t"`
	Kind   string `json:"kind"`
	Player string `json:"player"`
	Text   string `json:"text"`
}

type dashboard struct {
	mu           sync.Mutex
	history      []sample
	sessionStart *int64
	lastUp       *int64
	firstSeen    *int64
	upSamples    int64
	totalSamples int64
	events       []event
	eventKeys    map[string]bool
	latest       map[string]any
	lastSave     int64
}

func newDashboard() *dashboard {
	d := &dashboard{
		eventKeys: map[string]bool{},
		latest: map[string]any{
			"online": false, "version": nil, "motd": nil,
			"players_online": 0, "players_max": 20, "player_names": []string{},
			"tps_overall": nil, "tick_ms_overall": nil,
			"tps_dim0": nil, "tick_ms_dim0": nil, "dims": []any{},
			"pod_cpu_m": nil, "pod_mem_mib": nil, "view_distance": nil,
			"last_poll": nil, "last_error": nil,
		},
	}
	d.loadSnapshot()
	return d
}

func (d *dashboard) loadSnapshot() {
	data, err := os.ReadFile(stateFile)
	if err != nil {
		return
	}
	var snap map[string]json.RawMessage
	if json.Unmarshal(data, &snap) != nil {
		return
	}
	getI := func(k string) *int64 {
		var v *int64
		if raw, ok := snap[k]; ok {
			json.Unmarshal(raw, &v)
		}
		return v
	}
	d.sessionStart = getI("session_start")
	d.lastUp = getI("last_up")
	d.firstSeen = getI("first_seen")
	if v := getI("up_samples"); v != nil {
		d.upSamples = *v
	}
	if v := getI("total_samples"); v != nil {
		d.totalSamples = *v
	}
	if raw, ok := snap["latest"]; ok {
		var latest map[string]any
		if json.Unmarshal(raw, &latest) == nil {
			for k, v := range latest {
				d.latest[k] = v
			}
		}
	}
	// Python saved history/events but never reloaded them; loading them
	// keeps the chart across restarts (same on-disk format).
	if raw, ok := snap["history"]; ok {
		json.Unmarshal(raw, &d.history)
		if len(d.history) > maxSamples {
			d.history = d.history[len(d.history)-maxSamples:]
		}
	}
	if raw, ok := snap["events"]; ok {
		json.Unmarshal(raw, &d.events)
		for _, e := range d.events {
			d.eventKeys[fmt.Sprintf("%d\x00%s", e.T, e.Text)] = true
		}
	}
}

func (d *dashboard) saveSnapshotLocked() {
	snap := map[string]any{
		"session_start": d.sessionStart, "last_up": d.lastUp,
		"first_seen": d.firstSeen, "up_samples": d.upSamples,
		"total_samples": d.totalSamples, "latest": d.latest,
		"history": d.history, "events": d.events,
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if dir := dirOf(stateFile); dir != "" {
		os.MkdirAll(dir, 0o755)
	}
	tmp := stateFile + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, stateFile)
	}
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return ""
}

func f64p(v float64) *float64 { return &v }
func i64p(v int64) *int64     { return &v }

func (d *dashboard) pollOnce() {
	now := time.Now().Unix()
	s := sample{T: now}
	var errStr any
	d.mu.Lock()
	latest := make(map[string]any, len(d.latest))
	for k, v := range d.latest {
		latest[k] = v
	}
	d.mu.Unlock()
	latest["last_poll"] = now

	ping, err := mcPing(mcHost, mcPort)
	if err != nil {
		latest["online"] = false
		errStr = "ping: " + err.Error()
	} else {
		players, _ := ping["players"].(map[string]any)
		names := []string{}
		if sampleArr, ok := players["sample"].([]any); ok {
			for _, p := range sampleArr {
				if pm, ok := p.(map[string]any); ok {
					if n, ok := pm["name"].(string); ok && n != "" {
						names = append(names, n)
					}
				}
			}
		}
		latest["online"] = true
		if ver, ok := ping["version"].(map[string]any); ok {
			latest["version"] = ver["name"]
		}
		if desc, ok := ping["description"].(string); ok {
			latest["motd"] = desc
		} else if ping["description"] != nil {
			b, _ := json.Marshal(ping["description"])
			latest["motd"] = string(b)
		}
		online := intOf(players["online"], 0)
		latest["players_online"] = online
		latest["players_max"] = intOf(players["max"], 20)
		latest["player_names"] = names
		s.Online = true
		s.Players = online
		if rconPassword != "" {
			text, rerr := rconCommand(rconHost, rconPort, rconPassword, "forge tps")
			if rerr != nil {
				errStr = "rcon: " + rerr.Error()
			} else {
				overall, dims := parseTPS(text)
				if overall != nil {
					latest["tps_overall"] = overall.tps
					latest["tick_ms_overall"] = overall.tickMs
					s.TPS = f64p(overall.tps)
					s.TickMs = f64p(overall.tickMs)
				}
				if dim0, ok := dims[0]; ok {
					latest["tps_dim0"] = dim0.tps
					latest["tick_ms_dim0"] = dim0.tickMs
					s.Dim0Tick = f64p(dim0.tickMs)
				}
				type kv struct {
					id int
					e  tpsEntry
				}
				ranked := make([]kv, 0, len(dims))
				for id, e := range dims {
					ranked = append(ranked, kv{id, e})
				}
				sort.Slice(ranked, func(i, j int) bool { return ranked[i].e.tickMs > ranked[j].e.tickMs })
				dimsOut := []any{}
				for _, r := range ranked {
					if _, named := dimNames[r.id]; r.e.tickMs > 0.05 || named {
						dimsOut = append(dimsOut, map[string]any{
							"id": r.id, "name": dimName(r.id),
							"tps": r.e.tps, "tick_ms": r.e.tickMs,
						})
					}
					if len(dimsOut) >= 16 {
						break
					}
				}
				latest["dims"] = dimsOut
			}
		}
	}

	// Pod CPU/memory via Metrics API (best effort).
	if metrics := k8sGet("/apis/metrics.k8s.io/v1beta1/namespaces/gregtech/pods?labelSelector=app%3Dgregtech"); metrics != nil {
		if items, ok := metrics["items"].([]any); ok && len(items) > 0 {
			if item, ok := items[0].(map[string]any); ok {
				if containers, ok := item["containers"].([]any); ok && len(containers) > 0 {
					if c, ok := containers[0].(map[string]any); ok {
						if usage, ok := c["usage"].(map[string]any); ok {
							cpuM := parseCPUMillis(strOf(usage["cpu"]))
							memMiB := parseMemMiB(strOf(usage["memory"]))
							latest["pod_cpu_m"] = ptrOrNil(cpuM)
							latest["pod_mem_mib"] = ptrOrNil(memMiB)
							s.CPUM = cpuM
							s.MemMiB = memMiB
						}
					}
				}
			}
		}
	}
	// VIEW_DISTANCE from the gregtech Deployment env (best effort).
	if dep := k8sGet("/apis/apps/v1/namespaces/gregtech/deployments/gregtech"); dep != nil {
		if vd := digEnv(dep, "VIEW_DISTANCE"); vd != nil {
			latest["view_distance"] = *vd
		}
	}
	d.pollActivity(now)
	latest["last_error"] = errStr

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.firstSeen == nil {
		d.firstSeen = i64p(now)
	}
	d.totalSamples++
	if latest["online"] == true {
		d.upSamples++
		d.lastUp = i64p(now)
		if d.sessionStart == nil {
			d.sessionStart = i64p(now)
		}
	} else {
		d.sessionStart = nil
	}
	d.latest = latest
	d.history = append(d.history, s)
	if len(d.history) > maxSamples {
		d.history = d.history[len(d.history)-maxSamples:]
	}
	if now-d.lastSave >= 300 {
		d.lastSave = now
		d.saveSnapshotLocked()
	}
}

func ptrOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
func strOf(v any) string {
	s, _ := v.(string)
	return s
}
func intOf(v any, def int) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return def
}

func digEnv(dep map[string]any, name string) *string {
	spec, _ := dep["spec"].(map[string]any)
	tmpl, _ := spec["template"].(map[string]any)
	podSpec, _ := tmpl["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	if len(containers) == 0 {
		return nil
	}
	c, _ := containers[0].(map[string]any)
	envs, _ := c["env"].([]any)
	for _, e := range envs {
		em, _ := e.(map[string]any)
		if em["name"] == name {
			if v, ok := em["value"].(string); ok {
				return &v
			}
		}
	}
	return nil
}

func (d *dashboard) hourlyBuckets() []any {
	type bucket struct {
		playersMax, playersSum, n, tpsN, up int
		tpsSum                              float64
	}
	buckets := map[int64]*bucket{}
	for _, s := range d.history {
		hour := s.T - (s.T % 3600)
		b := buckets[hour]
		if b == nil {
			b = &bucket{}
			buckets[hour] = b
		}
		b.n++
		if s.Players > b.playersMax {
			b.playersMax = s.Players
		}
		b.playersSum += s.Players
		if s.TPS != nil {
			b.tpsSum += *s.TPS
			b.tpsN++
		}
		if s.Online {
			b.up++
		}
	}
	hours := make([]int64, 0, len(buckets))
	for h := range buckets {
		hours = append(hours, h)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i] < hours[j] })
	out := []any{}
	for _, h := range hours {
		b := buckets[h]
		var tpsAvg any
		if b.tpsN > 0 {
			tpsAvg = roundN(b.tpsSum/float64(b.tpsN), 2)
		}
		out = append(out, map[string]any{
			"t": h, "players_max": b.playersMax,
			"players_avg": roundN(float64(b.playersSum)/float64(b.n), 2),
			"tps_avg":     tpsAvg,
			"up_pct":      roundN(100*float64(b.up)/float64(b.n), 1),
		})
	}
	return out
}

func (d *dashboard) pollActivity(now int64) {
	pods := k8sGet("/api/v1/namespaces/gregtech/pods?labelSelector=app%3Dgregtech")
	if pods == nil {
		return
	}
	items, _ := pods["items"].([]any)
	podName := ""
	for _, it := range items {
		p, _ := it.(map[string]any)
		status, _ := p["status"].(map[string]any)
		if status["phase"] == "Running" {
			meta, _ := p["metadata"].(map[string]any)
			podName, _ = meta["name"].(string)
			break
		}
	}
	if podName == "" {
		return
	}
	text := k8sGetText("/api/v1/namespaces/gregtech/pods/" + podName + "/log?tailLines=600")
	if text == "" {
		return
	}
	fresh := parseLogEvents(text, now)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range fresh {
		key := fmt.Sprintf("%d\x00%s", e.T, e.Text)
		if !d.eventKeys[key] {
			d.eventKeys[key] = true
			d.events = append(d.events, e)
		}
	}
	sort.Slice(d.events, func(i, j int) bool { return d.events[i].T < d.events[j].T })
	if len(d.events) > maxEvents {
		d.events = d.events[len(d.events)-maxEvents:]
	}
	d.eventKeys = map[string]bool{}
	for _, e := range d.events {
		d.eventKeys[fmt.Sprintf("%d\x00%s", e.T, e.Text)] = true
	}
}

func (d *dashboard) status() map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	var uptimePct any
	if d.totalSamples > 0 {
		uptimePct = roundN(100*float64(d.upSamples)/float64(d.totalSamples), 1)
	}
	var ticks []float64
	for _, s := range d.history {
		if s.TickMs != nil {
			ticks = append(ticks, *s.TickMs)
		}
	}
	var tickStats any
	if len(ticks) > 0 {
		sort.Float64s(ticks)
		sum := 0.0
		for _, t := range ticks {
			sum += t
		}
		p95 := ticks[min(len(ticks)-1, int(float64(len(ticks))*0.95))]
		tickStats = map[string]any{
			"avg": roundN(sum/float64(len(ticks)), 2),
			"p95": roundN(p95, 2), "max": roundN(ticks[len(ticks)-1], 2),
			"samples": len(ticks),
		}
	}
	activity := make([]event, len(d.events))
	for i, e := range d.events {
		activity[len(d.events)-1-i] = e
	}
	hist := d.history
	if len(hist) > chartSamples {
		hist = hist[len(hist)-chartSamples:]
	}
	if hist == nil {
		hist = []sample{}
	}
	if activity == nil {
		activity = []event{}
	}
	return map[string]any{
		"online": d.latest["online"], "version": d.latest["version"],
		"motd": d.latest["motd"], "players_online": d.latest["players_online"],
		"players_max": d.latest["players_max"], "player_names": d.latest["player_names"],
		"tps_overall": d.latest["tps_overall"], "tick_ms_overall": d.latest["tick_ms_overall"],
		"tps_dim0": d.latest["tps_dim0"], "tick_ms_dim0": d.latest["tick_ms_dim0"],
		"dims": d.latest["dims"], "tick_stats": tickStats,
		"pod_cpu_m": d.latest["pod_cpu_m"], "pod_mem_mib": d.latest["pod_mem_mib"],
		"view_distance": d.latest["view_distance"],
		"session_start": d.sessionStart, "last_up": d.lastUp,
		"last_poll": d.latest["last_poll"], "last_error": d.latest["last_error"],
		"uptime_pct": uptimePct, "activity": activity,
		"history": hist, "history_hourly": d.hourlyBuckets(),
	}
}

var dash = newDashboard()
var world = newWorldData(worldDir)

func collectorLoop() {
	for {
		func() {
			defer func() { recover() }()
			dash.pollOnce()
		}()
		func() {
			defer func() { recover() }()
			world.refreshIfDue()
		}()
		time.Sleep(time.Duration(pollInterval) * time.Second)
	}
}

func send(w http.ResponseWriter, code int, body, ctype string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	w.Write([]byte(body))
}

func handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/" || r.URL.Path == "/index.html":
		send(w, 200, htmlPage, "text/html; charset=utf-8")
	case r.URL.Path == "/api/status":
		status := dash.status()
		status["world"] = world.status()
		b, _ := json.Marshal(status)
		send(w, 200, string(b), "application/json")
	case strings.HasPrefix(r.URL.Path, "/api/veins"):
		q := r.URL.Query()
		intParam := func(name string, def *int) *int {
			if v, err := strconv.Atoi(q.Get(name)); err == nil && q.Has(name) {
				return &v
			}
			return def
		}
		dim := intParam("dim", nil)
		baseX, baseZ := 140, 140
		if v := intParam("x", nil); v != nil {
			baseX = *v
		}
		if v := intParam("z", nil); v != nil {
			baseZ = *v
		}
		results, total := world.searchVeins(q.Get("q"), dim, baseX, baseZ)
		b, _ := json.Marshal(map[string]any{"veins": results, "total": total})
		send(w, 200, string(b), "application/json")
	case r.URL.Path == "/healthz":
		send(w, 200, "ok", "text/plain")
	default:
		send(w, 404, "not found", "text/plain")
	}
}

// certReloader serves the cert-manager leaf and re-reads it when the
// mounted secret rotates (mtime change), so renewals need no restart.
type certReloader struct {
	mu      sync.Mutex
	cert    *tls.Certificate
	certMod time.Time
	keyMod  time.Time
}

func (c *certReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cs, err1 := os.Stat(tlsCertFile)
	ks, err2 := os.Stat(tlsKeyFile)
	if c.cert == nil || (err1 == nil && err2 == nil &&
		(!cs.ModTime().Equal(c.certMod) || !ks.ModTime().Equal(c.keyMod))) {
		cert, err := tls.LoadX509KeyPair(tlsCertFile, tlsKeyFile)
		if err != nil {
			if c.cert != nil {
				log.Printf("tls reload failed, keeping old cert: %v", err)
				return c.cert, nil
			}
			return nil, err
		}
		c.cert = &cert
		if err1 == nil {
			c.certMod = cs.ModTime()
		}
		if err2 == nil {
			c.keyMod = ks.ModTime()
		}
		log.Printf("tls certificate loaded")
	}
	return c.cert, nil
}

func main() {
	go collectorLoop()
	addr := fmt.Sprintf("0.0.0.0:%d", httpPort)
	if tlsCertFile != "" && tlsKeyFile != "" {
		reloader := &certReloader{}
		if _, err := reloader.getCertificate(nil); err != nil {
			log.Fatalf("tls: %v", err)
		}
		srv := &http.Server{
			Addr:    addr,
			Handler: http.HandlerFunc(handler),
			TLSConfig: &tls.Config{
				MinVersion:     tls.VersionTLS12,
				GetCertificate: reloader.getCertificate,
			},
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("gtnh-dashboard listening on https://%s\n", addr)
		log.Fatal(srv.Serve(tls.NewListener(ln, srv.TLSConfig)))
	}
	fmt.Printf("gtnh-dashboard listening on :%d\n", httpPort)
	log.Fatal(http.ListenAndServe(addr, http.HandlerFunc(handler)))
}
