package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type TrackerRow struct {
	URL      string `json:"url"`
	OK       bool   `json:"ok"`
	Err      string `json:"err,omitempty"`
	Seeders  int64  `json:"seeders"`
	Leechers int64  `json:"leechers"`
	Peers    int    `json:"peers"`
}

// Row is one line in the window's list.
type Row struct {
	ID     int    `json:"id"`
	Ver    int64  `json:"ver"`
	Status string `json:"status"` // queued | checking | done
	Stage  string `json:"stage,omitempty"`
	PDone  int    `json:"pdone,omitempty"`
	PTotal int    `json:"ptotal,omitempty"`

	Name    string `json:"name"`
	Source  string `json:"source"`
	Hash    string `json:"hash,omitempty"`
	Magnet  string `json:"magnet,omitempty"`
	Size    int64  `json:"size"`
	Files   int    `json:"files"`
	Private bool   `json:"private"`

	Verdict     string       `json:"verdict,omitempty"`
	Reason      string       `json:"reason,omitempty"`
	Seeders     int64        `json:"seeders"`
	Leechers    int64        `json:"leechers"`
	Completed   int64        `json:"completed"`
	TrackersOK  int          `json:"trackersOk"`
	TrackersAll int          `json:"trackersAll"`
	Trackers    []TrackerRow `json:"trackers,omitempty"`
	DHTPeers    int          `json:"dht"`
	DHTNote     string       `json:"dhtNote,omitempty"`
	Probed      bool         `json:"probed"`
	Tried       int          `json:"tried"`
	Reachable   int          `json:"reachable"`
	Seeds       int          `json:"seeds"`
	Avail       float64      `json:"avail"`
	PieceMap    string       `json:"pieces,omitempty"`
	MetaFetched bool         `json:"metaFetched,omitempty"`
	Quick       bool         `json:"quick,omitempty"`
	Seconds     float64      `json:"seconds,omitempty"`
	CanSend     bool         `json:"canSend"`
	Sent        bool         `json:"sent,omitempty"`
}

type Settings struct {
	Quick    bool   `json:"quick"`
	DHT      bool   `json:"dht"`
	Extra    bool   `json:"extra"`
	Workers  int    `json:"workers"`
	Patience string `json:"patience"` // normal | thorough | max
}

func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "TorrentChecker", "settings.json")
}

func (s *Settings) normalize() {
	s.Workers = max(1, min(s.Workers, 16))
	if !slices.Contains(patienceLevels, s.Patience) {
		s.Patience = "thorough"
	}
}

func loadSettings() Settings {
	s := Settings{DHT: true, Extra: true, Workers: 4, Patience: "thorough"}
	if p := settingsPath(); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			json.Unmarshal(data, &s)
		}
	}
	s.normalize()
	return s
}

func saveSettings(s Settings) {
	p := settingsPath()
	if p == "" {
		return
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	if data, err := json.MarshalIndent(s, "", "  "); err == nil {
		os.WriteFile(p, data, 0o644)
	}
}

type App struct {
	mu       sync.Mutex
	rows     []*Row
	byID     map[int]*Row
	tors     map[int]*Torrent
	files    map[int][]byte // .torrent file to hand to the torrent app
	magnets  map[int]string // magnet link to hand over when there's no file
	nextID   int
	seq      int64 // bumped on every change
	version  int64 // last seq published to the window
	changed  chan struct{}
	paused   bool
	settings Settings
	running  map[int]context.CancelFunc
	extra    []string
	lastSeen time.Time
}

func newApp() *App {
	a := &App{
		byID:     map[int]*Row{},
		tors:     map[int]*Torrent{},
		files:    map[int][]byte{},
		magnets:  map[int]string{},
		nextID:   1,
		changed:  make(chan struct{}),
		running:  map[int]context.CancelFunc{},
		settings: loadSettings(),
		extra:    loadExtraTrackers(),
		lastSeen: time.Now(),
	}
	// Publish changes to the window at most 5 times a second.
	go func() {
		for range time.Tick(200 * time.Millisecond) {
			a.mu.Lock()
			if a.version != a.seq {
				a.version = a.seq
				close(a.changed)
				a.changed = make(chan struct{})
			}
			a.mu.Unlock()
		}
	}()
	return a
}

func (a *App) touch(r *Row) {
	a.seq++
	if r != nil {
		r.Ver = a.seq
	}
}

func resetResult(r *Row) {
	r.Verdict, r.Reason, r.Stage = "", "", ""
	r.PDone, r.PTotal = 0, 0
	r.Seeders, r.Leechers, r.Completed = -1, -1, -1
	r.TrackersOK, r.TrackersAll, r.Trackers = 0, 0, nil
	r.DHTPeers, r.DHTNote = -1, ""
	r.Probed, r.Tried, r.Reachable, r.Seeds = false, 0, 0, 0
	r.Avail, r.PieceMap, r.Seconds = -1, "", 0
}

func describeTorrent(r *Row, t *Torrent) {
	r.Name = t.DisplayName()
	r.Hash = t.Hex()
	r.Magnet = t.Magnet()
	r.Size, r.Files, r.Private = t.Size, t.NumFiles, t.Private
	switch {
	case t.FromFile:
		r.Source = filepath.Base(t.Input)
	case len(t.Input) > 7 && (t.Input[:7] == "magnet:" || t.Input[:7] == "MAGNET:"):
		r.Source = "Magnet link"
	default:
		r.Source = "Info hash"
	}
}

// addJobs puts new torrents on the list. Torrents already listed are skipped.
func (a *App) addJobs(jobs []job) (added, dupes, bad int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	known := map[[20]byte]bool{}
	for _, t := range a.tors {
		known[t.InfoHash] = true
	}
	for _, j := range jobs {
		r := &Row{ID: a.nextID}
		resetResult(r)
		if j.err != nil {
			r.Status, r.Verdict, r.Reason = "done", vError, j.err.Error()
			r.Name, r.Source, r.Size = j.label, j.label, -1
			bad++
		} else {
			if known[j.t.InfoHash] {
				dupes++
				continue
			}
			known[j.t.InfoHash] = true
			r.Status = "queued"
			describeTorrent(r, j.t)
			a.tors[r.ID] = j.t
			if j.t.Raw != nil {
				a.files[r.ID] = j.t.Raw
			}
			if strings.HasPrefix(strings.ToLower(j.t.Input), "magnet:") {
				a.magnets[r.ID] = j.t.Input
			} else {
				a.magnets[r.ID] = j.t.Magnet()
			}
			r.CanSend = true
			added++
		}
		a.nextID++
		a.rows = append(a.rows, r)
		a.byID[r.ID] = r
		a.touch(r)
	}
	a.dispatchLocked()
	return
}

func (a *App) optionsLocked() Options {
	o := defaultOptions()
	applyPatience(&o, a.settings.Patience)
	o.Quick = a.settings.Quick
	o.NoDHT = !a.settings.DHT
	if a.settings.Extra {
		o.ExtraTrackers = a.extra
	}
	return o
}

func (a *App) dispatchLocked() {
	if a.paused {
		return
	}
	for _, r := range a.rows {
		if len(a.running) >= a.settings.Workers {
			return
		}
		if r.Status == "queued" {
			a.startLocked(r)
		}
	}
}

func (a *App) startLocked(r *Row) {
	t := a.tors[r.ID]
	ctx, cancel := context.WithCancel(context.Background())
	a.running[r.ID] = cancel
	resetResult(r)
	r.Status = "checking"
	r.Stage = "Starting"
	r.Quick = a.settings.Quick
	a.touch(r)
	o := a.optionsLocked()
	id := r.ID
	go func() {
		res := checkTorrent(ctx, t, o, func(p Progress) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if row := a.byID[id]; row != nil && row.Status == "checking" && ctx.Err() == nil {
				row.Stage, row.PDone, row.PTotal = p.Stage, p.Done, p.Total
				if p.PieceMap != "" {
					row.PieceMap = p.PieceMap
				}
				a.touch(row)
			}
		})
		stopped := ctx.Err() != nil
		cancel()
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.running, id)
		row := a.byID[id]
		if row == nil {
			a.dispatchLocked()
			return
		}
		if stopped { // paused by the user: check it again later
			resetResult(row)
			row.Status = "queued"
		} else {
			fillRow(row, res)
			row.Status = "done"
			// Magnet whose file list we fetched: keep a ready-made .torrent for the app.
			if a.files[id] == nil && t.InfoRaw != nil {
				a.files[id] = buildTorrentFile(t.InfoRaw, t.Trackers)
			}
		}
		a.touch(row)
		a.dispatchLocked()
	}()
}

func fillRow(r *Row, res *Result) {
	t := res.T
	describeTorrent(r, t)
	r.Stage, r.PDone, r.PTotal = "", 0, 0
	r.Verdict, r.Reason = res.Verdict, res.Reason
	r.Seeders, r.Leechers, r.Completed = res.Seeders, res.Leechers, res.Completed
	r.TrackersOK, r.TrackersAll = res.TrackersOK, len(res.Trackers)
	r.Trackers = nil
	for _, tr := range res.Trackers {
		r.Trackers = append(r.Trackers, TrackerRow{URL: tr.URL, OK: tr.OK, Err: tr.Err, Seeders: tr.Seeders, Leechers: tr.Leechers, Peers: len(tr.Peers)})
	}
	r.DHTPeers, r.DHTNote = res.DHTPeers, res.DHTNote
	r.Probed, r.Tried, r.Reachable, r.Seeds = res.Probed, res.Tried, res.Reachable, res.Seeds
	r.Avail = res.Availability
	r.PieceMap = res.PieceMap
	r.MetaFetched = res.MetaFetched
	r.Seconds = res.Duration.Seconds()
}

func (a *App) setPaused(p bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.paused = p
	if p {
		for _, c := range a.running {
			c()
		}
	} else {
		a.dispatchLocked()
	}
	a.touch(nil)
}

func (a *App) recheck(ids []int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range ids {
		r := a.byID[id]
		if r == nil || r.Status != "done" || a.tors[id] == nil {
			continue
		}
		resetResult(r)
		r.Status = "queued"
		a.touch(r)
	}
	a.dispatchLocked()
}

func (a *App) remove(ids []int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	del := map[int]bool{}
	for _, id := range ids {
		del[id] = true
		if c := a.running[id]; c != nil {
			c()
		}
		delete(a.byID, id)
		delete(a.tors, id)
		delete(a.files, id)
		delete(a.magnets, id)
	}
	kept := a.rows[:0]
	for _, r := range a.rows {
		if !del[r.ID] {
			kept = append(kept, r)
		}
	}
	a.rows = kept
	a.touch(nil)
}

// reset empties the list and stops all checks.
func (a *App) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.running {
		c()
	}
	a.rows = nil
	a.byID = map[int]*Row{}
	a.tors = map[int]*Torrent{}
	a.files = map[int][]byte{}
	a.magnets = map[int]string{}
	a.paused = false
	a.touch(nil)
}

func (a *App) setSettings(s Settings) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s.normalize()
	a.settings = s
	saveSettings(s)
	a.touch(nil)
	a.dispatchLocked()
}

type stateResp struct {
	Version  int64    `json:"version"`
	IDs      []int    `json:"ids"`
	Rows     []*Row   `json:"rows"`
	Paused   bool     `json:"paused"`
	Settings Settings `json:"settings"`
	Running  int      `json:"running"`
	AppVer   string   `json:"appVersion"`
}

// state returns everything that changed after version `since`, waiting up to
// `wait` for something to change first.
func (a *App) state(ctx context.Context, since int64, wait time.Duration) stateResp {
	a.mu.Lock()
	a.lastSeen = time.Now()
	if a.version == since && wait > 0 {
		ch := a.changed
		a.mu.Unlock()
		select {
		case <-ch:
		case <-time.After(wait):
		case <-ctx.Done():
		}
		a.mu.Lock()
	}
	defer a.mu.Unlock()
	s := stateResp{Version: a.version, Paused: a.paused, Settings: a.settings, Running: len(a.running), AppVer: appVersion, IDs: []int{}, Rows: []*Row{}}
	for _, r := range a.rows {
		s.IDs = append(s.IDs, r.ID)
		if r.Ver > since {
			cp := *r
			s.Rows = append(s.Rows, &cp)
		}
	}
	return s
}

func (a *App) csvReport() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM so Excel shows names correctly
	w := csv.NewWriter(&buf)
	w.Write([]string{"Verdict", "Reason", "Name", "Size", "Size (bytes)", "Files", "Info hash", "Private",
		"Tracker seeders", "Tracker leechers", "Completed", "Trackers answered", "Trackers asked",
		"DHT peers", "Peers tested", "Peers answered", "Full seeds found", "Pieces available %",
		"Seconds", "Source", "Magnet link"})
	num := func(n int64) string {
		if n < 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	for _, r := range a.rows {
		verdict := verdictLabel(r.Verdict)
		if r.Status != "done" {
			verdict = "Not checked yet"
		}
		size, sizeB, avail, dht, secs := "", "", "", "", ""
		if r.Size >= 0 {
			size, sizeB = humanSize(r.Size), strconv.FormatInt(r.Size, 10)
		}
		if r.Avail >= 0 {
			avail = fmt.Sprintf("%.1f", r.Avail)
		}
		if r.DHTPeers >= 0 {
			dht = strconv.Itoa(r.DHTPeers)
		}
		if r.Seconds > 0 {
			secs = fmt.Sprintf("%.0f", r.Seconds)
		}
		priv := "no"
		if r.Private {
			priv = "yes"
		}
		w.Write([]string{verdict, r.Reason, r.Name, size, sizeB, strconv.Itoa(r.Files), r.Hash, priv,
			num(r.Seeders), num(r.Leechers), num(r.Completed), strconv.Itoa(r.TrackersOK), strconv.Itoa(r.TrackersAll),
			dht, strconv.Itoa(r.Tried), strconv.Itoa(r.Reachable), strconv.Itoa(r.Seeds), avail, secs, r.Source, r.Magnet})
	}
	w.Flush()
	return buf.Bytes()
}

func verdictLabel(v string) string {
	switch v {
	case vAlive:
		return "Alive"
	case vProbably:
		return "Probably OK"
	case vRisky:
		return "Risky"
	case vStuck:
		return "Stuck"
	case vDead:
		return "Dead"
	case vUnknown:
		return "Unknown"
	case vError:
		return "Error"
	}
	return v
}
