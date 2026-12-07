package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed ui/index.html
var indexHTML string

// The window talks to the checker over a private address on this PC only
// (127.0.0.1), protected by a random token.
type server struct {
	app   *App
	addr  string
	token string
}

func startServer(a *App) (*server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tok := make([]byte, 16)
	rand.Read(tok)
	s := &server{app: a, addr: ln.Addr().String(), token: hex.EncodeToString(tok)}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.index)
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/api/state", s.auth(s.state))
	mux.HandleFunc("/api/add", s.auth(s.add))
	mux.HandleFunc("/api/action", s.auth(s.action))
	mux.HandleFunc("/api/settings", s.auth(s.settings))
	mux.HandleFunc("/api/report.csv", s.auth(s.report))
	srv := &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return s, nil
}

func (s *server) url() string { return "http://" + s.addr + "/?t=" + s.token }

func (s *server) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.addr { // blocks DNS-rebinding tricks from websites
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

func (s *server) okToken(r *http.Request) bool {
	t := r.Header.Get("X-Token")
	if t == "" {
		t = r.URL.Query().Get("t")
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.okToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" || !s.okToken(r) {
		http.Error(w, "Open Torrent Checker from its own window.", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'")
	io.WriteString(w, strings.Replace(indexHTML, "{{TOKEN}}", s.token, 1))
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *server) state(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("v"), 10, 64)
	writeJSON(w, s.app.state(r.Context(), since, 25*time.Second))
}

type addItem struct {
	Type string `json:"type"` // text | file
	Text string `json:"text"`
	Name string `json:"name"`
	Data string `json:"data"` // base64
}

func (s *server) add(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []addItem `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var jobs []job
	textItems := 0
	for _, it := range req.Items {
		switch it.Type {
		case "text":
			textItems++
			jobs = append(jobs, gatherJobs(splitText(it.Text), true)...)
		case "file":
			data, err := base64.StdEncoding.DecodeString(it.Data)
			if err != nil {
				continue
			}
			jobs = append(jobs, jobsFromFile(it.Name, data)...)
		}
	}
	added, dupes, bad := s.app.addJobs(jobs)
	msg := ""
	switch {
	case len(jobs) == 0 && textItems > 0:
		msg = "No magnet links or info hashes found in that text."
	case len(jobs) == 0:
		msg = "Nothing to add. Drop .torrent files, folders of them, or .txt files with magnet links."
	default:
		var parts []string
		if added > 0 {
			parts = append(parts, fmt.Sprintf("Added %s.", plural(int64(added), "torrent", "torrents")))
		}
		if dupes > 0 {
			parts = append(parts, fmt.Sprintf("%s already in the list.", plural(int64(dupes), "was", "were")))
		}
		if bad > 0 {
			parts = append(parts, fmt.Sprintf("%s couldn't be read.", plural(int64(bad), "item", "items")))
		}
		msg = strings.Join(parts, " ")
	}
	writeJSON(w, map[string]interface{}{"added": added, "dupes": dupes, "bad": bad, "message": msg})
}

func (s *server) action(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		IDs    []int  `json:"ids"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "pause":
		s.app.setPaused(true)
	case "resume":
		s.app.setPaused(false)
	case "recheck":
		s.app.recheck(req.IDs)
	case "remove":
		s.app.remove(req.IDs)
	case "reset":
		s.app.reset()
	case "send":
		writeJSON(w, s.app.sendToClient(req.IDs))
		return
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	var st Settings
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&st); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.app.setSettings(st)
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *server) report(w http.ResponseWriter, r *http.Request) {
	name := "TorrentCheck_" + time.Now().Format("2006-01-02_15-04") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Write(s.app.csvReport())
}
