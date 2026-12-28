package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var formatCodeRe = regexp.MustCompile("§.")

func stripFormat(s string) string {
	return strings.TrimSpace(formatCodeRe.ReplaceAllString(s, ""))
}

func questUUID(low, high int64) string {
	return fmt.Sprintf("%016x%016x", uint64(high), uint64(low))
}

// ---- NBT parser ----

type nbtReader struct {
	data []byte
	pos  int
}

func (r *nbtReader) take(n int) ([]byte, error) {
	if r.pos+n > len(r.data) {
		return nil, errors.New("NBT EOF")
	}
	b := r.data[r.pos : r.pos+n]
	r.pos += n
	return b, nil
}
func (r *nbtReader) readString() (string, error) {
	b, err := r.take(2)
	if err != nil {
		return "", err
	}
	length := int(binary.BigEndian.Uint16(b))
	s, err := r.take(length)
	return string(s), err
}
func (r *nbtReader) payload(tag byte) (any, error) {
	switch tag {
	case 1:
		b, err := r.take(1)
		if err != nil {
			return nil, err
		}
		return int64(int8(b[0])), nil
	case 2:
		b, err := r.take(2)
		if err != nil {
			return nil, err
		}
		return int64(int16(binary.BigEndian.Uint16(b))), nil
	case 3:
		b, err := r.take(4)
		if err != nil {
			return nil, err
		}
		return int64(int32(binary.BigEndian.Uint32(b))), nil
	case 4:
		b, err := r.take(8)
		if err != nil {
			return nil, err
		}
		return int64(binary.BigEndian.Uint64(b)), nil
	case 5:
		b, err := r.take(4)
		if err != nil {
			return nil, err
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), nil
	case 6:
		b, err := r.take(8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case 7:
		b, err := r.take(4)
		if err != nil {
			return nil, err
		}
		return r.take(int(int32(binary.BigEndian.Uint32(b))))
	case 8:
		return r.readString()
	case 9:
		tb, err := r.take(1)
		if err != nil {
			return nil, err
		}
		lb, err := r.take(4)
		if err != nil {
			return nil, err
		}
		length := int(int32(binary.BigEndian.Uint32(lb)))
		out := make([]any, 0, length)
		for i := 0; i < length; i++ {
			v, err := r.payload(tb[0])
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 10:
		out := map[string]any{}
		for {
			tb, err := r.take(1)
			if err != nil {
				return nil, err
			}
			if tb[0] == 0 {
				return out, nil
			}
			name, err := r.readString()
			if err != nil {
				return nil, err
			}
			v, err := r.payload(tb[0])
			if err != nil {
				return nil, err
			}
			out[name] = v
		}
	case 11:
		lb, err := r.take(4)
		if err != nil {
			return nil, err
		}
		length := int(int32(binary.BigEndian.Uint32(lb)))
		out := make([]int64, 0, length)
		for i := 0; i < length; i++ {
			b, err := r.take(4)
			if err != nil {
				return nil, err
			}
			out = append(out, int64(int32(binary.BigEndian.Uint32(b))))
		}
		return out, nil
	case 12:
		lb, err := r.take(4)
		if err != nil {
			return nil, err
		}
		length := int(int32(binary.BigEndian.Uint32(lb)))
		out := make([]int64, 0, length)
		for i := 0; i < length; i++ {
			b, err := r.take(8)
			if err != nil {
				return nil, err
			}
			out = append(out, int64(binary.BigEndian.Uint64(b)))
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown NBT tag %d", tag)
}

func parseNBT(data []byte) (map[string]any, error) {
	r := &nbtReader{data: data}
	tb, err := r.take(1)
	if err != nil {
		return nil, err
	}
	if tb[0] != 10 {
		return nil, errors.New("root is not a compound")
	}
	if _, err := r.readString(); err != nil {
		return nil, err
	}
	v, err := r.payload(10)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func readGzipNBT(path string) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(gz)
	if err != nil {
		return nil, err
	}
	return parseNBT(data)
}

var _ = bytes.MinRead

// ---- World data ----

type questLine struct {
	name   string
	order  int64
	quests map[string]bool
}

type vein struct {
	Dim      any    `json:"dim"`
	Type     string `json:"type"`
	X        int64  `json:"x"`
	Z        int64  `json:"z"`
	Depleted bool   `json:"depleted"`
	Dist     *int   `json:"dist,omitempty"`
}

type worldData struct {
	dir          string
	mu           sync.Mutex
	data         map[string]any
	veins        []vein
	questDBMtime int64
	questNames   map[string]string
	questLines   []questLine
	questPrereqs map[string]map[string]bool
	questVis     map[string]string
	lastRefresh  int64
}

func emptyWorld() map[string]any {
	return map[string]any{
		"available": false, "quests_total": nil, "leaderboard": []any{},
		"recent": []any{}, "players": []any{}, "chapters": []any{},
		"next_quests": []any{}, "game": nil, "backups": nil,
		"race": []any{}, "completions_24h": 0,
	}
}

func newWorldData(dir string) *worldData {
	return &worldData{dir: dir, data: emptyWorld()}
}

func (w *worldData) refreshIfDue() {
	now := time.Now().Unix()
	if now-w.lastRefresh < int64(worldRefresh) {
		return
	}
	w.lastRefresh = now
	data, err := w.collect()
	if err != nil {
		data = emptyWorld()
	}
	w.mu.Lock()
	w.data = data
	w.mu.Unlock()
}

func (w *worldData) status() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data
}

func jsonMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func jsonNum(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}
func jsonStr(v any) string {
	s, _ := v.(string)
	return s
}
func readJSONFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(data, &out)
	return out, err
}

func (w *worldData) loadQuestDB() error {
	path := filepath.Join(w.dir, "betterquesting", "QuestDatabase.json")
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	mtime := fi.ModTime().UnixNano()
	if mtime == w.questDBMtime && len(w.questNames) > 0 {
		return nil
	}
	db, err := readJSONFile(path)
	if err != nil {
		return err
	}
	names := map[string]string{}
	prereqs := map[string]map[string]bool{}
	visibility := map[string]string{}
	for _, v := range jsonMap(db["questDatabase:9"]) {
		entry := jsonMap(v)
		uuid := questUUID(jsonNum(entry["questIDLow:4"]), jsonNum(entry["questIDHigh:4"]))
		props := jsonMap(jsonMap(entry["properties:10"])["betterquesting:10"])
		name := stripFormat(jsonStr(props["name:8"]))
		if name == "" {
			name = "Unnamed quest"
		}
		names[uuid] = name
		vis := jsonStr(props["visibility:8"])
		if vis == "" {
			vis = "NORMAL"
		}
		visibility[uuid] = vis
		pre := map[string]bool{}
		for _, rv := range jsonMap(entry["preRequisites:9"]) {
			req := jsonMap(rv)
			pre[questUUID(jsonNum(req["questIDLow:4"]), jsonNum(req["questIDHigh:4"]))] = true
		}
		prereqs[uuid] = pre
	}
	var lines []questLine
	for _, v := range jsonMap(db["questLines:9"]) {
		entry := jsonMap(v)
		props := jsonMap(jsonMap(entry["properties:10"])["betterquesting:10"])
		quests := map[string]bool{}
		for _, qv := range jsonMap(entry["quests:9"]) {
			q := jsonMap(qv)
			quests[questUUID(jsonNum(q["questIDLow:4"]), jsonNum(q["questIDHigh:4"]))] = true
		}
		name := stripFormat(jsonStr(props["name:8"]))
		if name == "" {
			name = "Chapter"
		}
		lines = append(lines, questLine{name, jsonNum(entry["order:3"]), quests})
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].order < lines[j].order })
	w.questNames, w.questLines, w.questPrereqs, w.questVis = names, lines, prereqs, visibility
	w.questDBMtime = mtime
	return nil
}

func (w *worldData) playerNames() map[string]string {
	names := map[string]string{}
	cache, err := readJSONFile(filepath.Join(w.dir, "betterquesting", "NameCache.json"))
	if err != nil {
		return names
	}
	for _, v := range jsonMap(cache["nameCache:9"]) {
		entry := jsonMap(v)
		if jsonStr(entry["uuid:8"]) != "" && jsonStr(entry["name:8"]) != "" {
			names[jsonStr(entry["uuid:8"])] = jsonStr(entry["name:8"])
		}
	}
	return names
}

func (w *worldData) collect() (map[string]any, error) {
	if err := w.loadQuestDB(); err != nil {
		return nil, err
	}
	names := w.playerNames()
	total := len(w.questNames)
	type lbEntry struct {
		out  map[string]any
		done map[string]bool
	}
	var leaderboard []lbEntry
	var recent []map[string]any
	type raceSeries struct {
		name  string
		times []int64
	}
	var race []raceSeries
	players := map[string]map[string]any{}

	progressDir := filepath.Join(w.dir, "betterquesting", "QuestProgress")
	entries, err := os.ReadDir(progressDir)
	if err != nil {
		return nil, err
	}
	var fnames []string
	for _, e := range entries {
		fnames = append(fnames, e.Name())
	}
	sort.Strings(fnames)
	for _, fname := range fnames {
		if !strings.HasSuffix(fname, ".json") {
			continue
		}
		uuid := fname[:len(fname)-5]
		progress, err := readJSONFile(filepath.Join(progressDir, fname))
		if err != nil {
			continue
		}
		completed := map[string]int64{}
		for _, v := range jsonMap(progress["questProgress:9"]) {
			entry := jsonMap(v)
			comp := jsonMap(entry["completed:9"])
			if len(comp) == 0 {
				continue
			}
			quuid := questUUID(jsonNum(entry["questIDLow:4"]), jsonNum(entry["questIDHigh:4"]))
			var ts int64
			for _, rv := range comp {
				if t := jsonNum(jsonMap(rv)["timestamp:4"]); t > ts {
					ts = t
				}
			}
			completed[quuid] = ts
		}
		name := names[uuid]
		if name == "" {
			name = uuid[:8]
		}
		var racePoints []int64
		for _, ts := range completed {
			if ts != 0 {
				racePoints = append(racePoints, ts/1000)
			}
		}
		sort.Slice(racePoints, func(i, j int) bool { return racePoints[i] < racePoints[j] })
		race = append(race, raceSeries{name, racePoints})
		var chapter any
		if len(completed) > 0 {
			latestUUID, varLatest := "", int64(-1)
			for u, ts := range completed {
				if ts > varLatest {
					varLatest, latestUUID = ts, u
				}
			}
			for _, line := range w.questLines {
				if line.quests[latestUUID] {
					chapter = line.name
					break
				}
			}
			for quuid, ts := range completed {
				if ts != 0 {
					qname := w.questNames[quuid]
					if qname == "" {
						qname = "Unknown quest"
					}
					recent = append(recent, map[string]any{
						"player": name, "quest": qname, "t": ts / 1000,
					})
				}
			}
		}
		var pct any
		if total > 0 {
			pct = roundN(100*float64(len(completed))/float64(total), 1)
		}
		done := map[string]bool{}
		for u := range completed {
			done[u] = true
		}
		leaderboard = append(leaderboard, lbEntry{map[string]any{
			"name": name, "uuid": uuid, "completed": len(completed),
			"pct": pct, "chapter": chapter,
		}, done})
		players[uuid] = map[string]any{"name": name, "uuid": uuid}
	}
	sort.Slice(leaderboard, func(i, j int) bool {
		return leaderboard[i].out["completed"].(int) > leaderboard[j].out["completed"].(int)
	})
	sort.Slice(recent, func(i, j int) bool { return recent[i]["t"].(int64) > recent[j]["t"].(int64) })
	if len(recent) > 12 {
		recent = recent[:12]
	}
	partyDone := map[string]bool{}
	lbOut := []any{}
	for _, e := range leaderboard {
		for u := range e.done {
			partyDone[u] = true
		}
		lbOut = append(lbOut, e.out)
	}
	chapters := []any{}
	questLineOf := map[string]string{}
	for _, line := range w.questLines {
		done := 0
		for u := range line.quests {
			if _, ok := questLineOf[u]; !ok {
				questLineOf[u] = line.name
			}
			if partyDone[u] {
				done++
			}
		}
		var pct any
		if len(line.quests) > 0 {
			pct = roundN(100*float64(done)/float64(len(line.quests)), 1)
		}
		chapters = append(chapters, map[string]any{
			"name": line.name, "done": done, "total": len(line.quests), "pct": pct,
		})
	}
	nextByChapter := map[string][]string{}
	for quuid, name := range w.questNames {
		if partyDone[quuid] {
			continue
		}
		if w.questVis[quuid] == "SECRET" || w.questVis[quuid] == "HIDDEN" {
			continue
		}
		met := true
		for pre := range w.questPrereqs[quuid] {
			if !partyDone[pre] {
				met = false
				break
			}
		}
		if !met {
			continue
		}
		chapter := questLineOf[quuid]
		if chapter == "" {
			chapter = "Uncategorized"
		}
		nextByChapter[chapter] = append(nextByChapter[chapter], name)
	}
	lineOrder := map[string]int64{}
	for _, line := range w.questLines {
		lineOrder[line.name] = line.order
	}
	var nextChapters []string
	for c := range nextByChapter {
		nextChapters = append(nextChapters, c)
	}
	sort.Slice(nextChapters, func(i, j int) bool {
		oi, oj := int64(9999), int64(9999)
		if v, ok := lineOrder[nextChapters[i]]; ok {
			oi = v
		}
		if v, ok := lineOrder[nextChapters[j]]; ok {
			oj = v
		}
		return oi < oj
	})
	nextQuests := []any{}
	for _, chapter := range nextChapters {
		qs := nextByChapter[chapter]
		sort.Strings(qs)
		if len(qs) > 8 {
			qs = qs[:8]
		}
		nextQuests = append(nextQuests, map[string]any{
			"chapter": chapter, "count": len(nextByChapter[chapter]), "quests": qs,
		})
	}
	playersOut := []any{}
	for uuid, player := range players {
		for k, v := range w.playerStats(uuid) {
			player[k] = v
		}
		for k, v := range w.playerPosition(uuid) {
			player[k] = v
		}
		playersOut = append(playersOut, player)
	}
	sort.Slice(playersOut, func(i, j int) bool {
		return strings.ToLower(playersOut[i].(map[string]any)["name"].(string)) <
			strings.ToLower(playersOut[j].(map[string]any)["name"].(string))
	})
	w.veins = w.collectVeins()
	cutoff := time.Now().Unix() - 86400
	completions24h := 0
	raceOut := []any{}
	for _, series := range race {
		var points [][2]int64
		for _, t := range series.times {
			if t >= cutoff {
				completions24h++
			}
			day := t - (t % 86400)
			if len(points) > 0 && points[len(points)-1][0] == day {
				points[len(points)-1][1]++
			} else {
				prev := int64(0)
				if len(points) > 0 {
					prev = points[len(points)-1][1]
				}
				points = append(points, [2]int64{day, prev + 1})
			}
		}
		if points == nil {
			points = [][2]int64{}
		}
		raceOut = append(raceOut, map[string]any{"name": series.name, "points": points})
	}
	if recent == nil {
		recent = []map[string]any{}
	}
	return map[string]any{
		"available": true, "quests_total": total, "leaderboard": lbOut,
		"recent": recent, "chapters": chapters, "next_quests": nextQuests,
		"game": w.gameState(), "backups": w.backupState(),
		"race": raceOut, "completions_24h": completions24h,
		"vein_count": len(w.veins), "players": playersOut,
	}, nil
}

func nbtIntSlice(v any) []int64 {
	if s, ok := v.([]int64); ok {
		return s
	}
	if arr, ok := v.([]any); ok {
		out := make([]int64, len(arr))
		for i, e := range arr {
			if n, ok := e.(int64); ok {
				out[i] = n
			}
		}
		return out
	}
	return nil
}

func (w *worldData) collectVeins() []vein {
	var veins []vein
	pattern := filepath.Join(filepath.Dir(w.dir), "visualprospecting", "server", "*", "DIM*.dat")
	paths, _ := filepath.Glob(pattern)
	for _, path := range paths {
		root, err := readGzipNBT(path)
		if err != nil {
			continue
		}
		ores := jsonMap(root["ores"])
		var palette []string
		if arr, ok := ores["palette"].([]any); ok {
			for _, e := range arr {
				palette = append(palette, jsonStr(e))
			}
		}
		chunkX := nbtIntSlice(ores["chunkX"])
		chunkZ := nbtIntSlice(ores["chunkZ"])
		typeIdx := nbtIntSlice(ores["veinTypeIndex"])
		depleted, _ := ores["depleted"].([]byte)
		n := min(len(chunkX), min(len(chunkZ), len(typeIdx)))
		for i := 0; i < n; i++ {
			idx := typeIdx[i]
			vtype := "unknown"
			if idx >= 0 && idx < int64(len(palette)) {
				vtype = palette[idx]
			}
			veins = append(veins, vein{
				Dim: root["dim"], Type: vtype,
				X: chunkX[i]*16 + 8, Z: chunkZ[i]*16 + 8,
				Depleted: i < len(depleted) && depleted[i] != 0,
			})
		}
	}
	return veins
}

func (w *worldData) searchVeins(query string, dim *int, baseX, baseZ int) ([]vein, int) {
	query = strings.ToLower(query)
	results := []vein{}
	for _, v := range w.veins {
		if dim != nil {
			d, ok := v.Dim.(int64)
			if !ok || int(d) != *dim {
				continue
			}
		}
		if query != "" && !strings.Contains(strings.ToLower(v.Type), query) {
			continue
		}
		dx := float64(v.X - int64(baseX))
		dz := float64(v.Z - int64(baseZ))
		dist := int(math.Sqrt(dx*dx + dz*dz))
		r := v
		r.Dist = &dist
		results = append(results, r)
	}
	sort.Slice(results, func(i, j int) bool { return *results[i].Dist < *results[j].Dist })
	if len(results) > 50 {
		results = results[:50]
	}
	return results, len(w.veins)
}

func (w *worldData) gameState() any {
	root, err := readGzipNBT(filepath.Join(w.dir, "level.dat"))
	if err != nil {
		return nil
	}
	data := jsonMap(root["Data"])
	dayTime, _ := data["DayTime"].(int64)
	totalTime, _ := data["Time"].(int64)
	minutes := int(float64(dayTime%24000) / 1000.0 * 60)
	hour := (6 + minutes/60) % 24
	raining, _ := data["raining"].(int64)
	thundering, _ := data["thundering"].(int64)
	return map[string]any{
		"day":        totalTime/24000 + 1,
		"time":       fmt.Sprintf("%02d:%02d", hour, minutes%60),
		"raining":    raining != 0,
		"thundering": thundering != 0,
		"spawn":      []any{data["SpawnX"], data["SpawnY"], data["SpawnZ"]},
	}
}

func (w *worldData) backupState() any {
	backupsDir := filepath.Join(filepath.Dir(w.dir), "backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return nil
	}
	type zipInfo struct {
		mtime int64
		size  int64
	}
	var zips []zipInfo
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".zip") {
			if fi, err := e.Info(); err == nil {
				zips = append(zips, zipInfo{fi.ModTime().Unix(), fi.Size()})
			}
		}
	}
	sort.Slice(zips, func(i, j int) bool { return zips[i].mtime < zips[j].mtime })
	var worldBytes int64
	filepath.Walk(w.dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			worldBytes += info.Size()
		}
		return nil
	})
	var latestT, latestMB any
	var totalZip int64
	for _, z := range zips {
		totalZip += z.size
	}
	if len(zips) > 0 {
		latestT = zips[len(zips)-1].mtime
		latestMB = roundN(float64(zips[len(zips)-1].size)/1048576, 0)
	}
	return map[string]any{
		"count": len(zips), "latest_t": latestT, "latest_mb": latestMB,
		"total_mb": roundN(float64(totalZip)/1048576, 0),
		"world_mb": roundN(float64(worldBytes)/1048576, 0),
	}
}

func (w *worldData) playerStats(uuid string) map[string]any {
	out := map[string]any{
		"playtime_h": nil, "deaths": nil, "mob_kills": nil,
		"player_kills": nil, "sessions": nil,
	}
	stats, err := readJSONFile(filepath.Join(w.dir, "stats", uuid+".json"))
	if err != nil {
		return out
	}
	if ticks, ok := stats["stat.playOneMinute"].(float64); ok {
		out["playtime_h"] = roundN(ticks/72000.0, 1)
	}
	out["deaths"] = stats["stat.deaths"]
	out["mob_kills"] = stats["stat.mobKills"]
	out["player_kills"] = stats["stat.playerKills"]
	out["sessions"] = stats["stat.leaveGame"]
	return out
}

func (w *worldData) playerPosition(uuid string) map[string]any {
	out := map[string]any{
		"pos": nil, "dimension": nil, "health": nil, "xp_level": nil,
	}
	root, err := readGzipNBT(filepath.Join(w.dir, "playerdata", uuid+".dat"))
	if err != nil {
		return out
	}
	if pos, ok := root["Pos"].([]any); ok && len(pos) == 3 {
		rounded := make([]float64, 3)
		for i, v := range pos {
			if f, ok := v.(float64); ok {
				rounded[i] = roundN(f, 1)
			}
		}
		out["pos"] = rounded
	}
	out["dimension"] = root["Dimension"]
	if health, ok := root["Health"].(float64); ok {
		out["health"] = roundN(health, 1)
	}
	out["xp_level"] = root["XpLevel"]
	return out
}
