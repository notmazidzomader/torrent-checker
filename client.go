package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// errNoApp means Windows has no app set to open .torrent files / magnet links.
var errNoApp = errors.New("no torrent app is set to open .torrent files or magnet links")

// openExternal hands a file or link to the app Windows opens it with.
// It's a variable so tests can replace it.
var openExternal = platformOpen

func sentDir() string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "TorrentChecker", "Sent")
}

// cleanSentDir removes handed-over .torrent copies older than a week.
func cleanSentDir() {
	dir := sentDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 7*24*time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func safeFileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100])
	}
	s = strings.TrimRight(s, ". ")
	if s == "" {
		s = "torrent"
	}
	return s
}

// fitMagnet keeps a magnet link short enough for Windows to pass along
// (about 2,000 characters), dropping trackers from the end if needed.
func fitMagnet(m string) string {
	if len(m) <= 2000 {
		return m
	}
	t, err := parseMagnet(m)
	if err != nil {
		return m[:2000]
	}
	s := "magnet:?xt=urn:btih:" + t.Hex()
	if t.Name != "" {
		s += "&dn=" + url.QueryEscape(t.Name)
	}
	for _, tr := range t.Trackers {
		add := "&tr=" + url.QueryEscape(tr)
		if len(s)+len(add) > 2000 {
			break
		}
		s += add
	}
	return s
}

type sendResult struct {
	Sent    int      `json:"sent"`
	Failed  []string `json:"failed"`
	Message string   `json:"message"`
}

// sendToClient gives the chosen torrents to the user's torrent app: the
// .torrent file when we have one, otherwise the magnet link.
func (a *App) sendToClient(ids []int) sendResult {
	type item struct {
		id     int
		name   string
		hash   string
		file   []byte
		magnet string
	}
	a.mu.Lock()
	var items []item
	for _, id := range ids {
		r := a.byID[id]
		if r == nil || !r.CanSend {
			continue
		}
		items = append(items, item{id: id, name: r.Name, hash: r.Hash, file: a.files[id], magnet: a.magnets[id]})
	}
	a.mu.Unlock()

	res := sendResult{Failed: []string{}}
	if len(items) == 0 {
		res.Message = "Nothing to add: the selected items couldn't be read."
		return res
	}
	dir := sentDir()
	os.MkdirAll(dir, 0o755)
	for i, it := range items {
		target := ""
		if it.file != nil {
			short := it.hash
			if len(short) > 8 {
				short = short[:8]
			}
			p := filepath.Join(dir, safeFileName(it.name)+" ["+short+"].torrent")
			if err := os.WriteFile(p, it.file, 0o644); err == nil {
				target = p
			}
		}
		if target == "" {
			target = fitMagnet(it.magnet)
		}
		if err := openExternal(target); err != nil {
			if errors.Is(err, errNoApp) && res.Sent == 0 {
				res.Message = "Windows has no torrent app set up to open these. Install one (for example qBittorrent), or make it the default for .torrent files and magnet links in Settings > Apps > Default apps."
				return res
			}
			res.Failed = append(res.Failed, it.name)
			continue
		}
		res.Sent++
		a.mu.Lock()
		if r := a.byID[it.id]; r != nil {
			r.Sent = true
			a.touch(r)
		}
		a.mu.Unlock()
		if i < len(items)-1 {
			time.Sleep(200 * time.Millisecond) // let the app take them one at a time
		}
	}
	switch {
	case len(res.Failed) == 0:
		res.Message = fmt.Sprintf("Sent %s to your torrent app.", plural(int64(res.Sent), "torrent", "torrents"))
	case res.Sent == 0:
		res.Message = "Windows couldn't open any of them in your torrent app."
	default:
		res.Message = fmt.Sprintf("Sent %d. %s couldn't be opened: %s", res.Sent, plural(int64(len(res.Failed)), "torrent", "torrents"), shorten(strings.Join(res.Failed, ", "), 120))
	}
	return res
}
