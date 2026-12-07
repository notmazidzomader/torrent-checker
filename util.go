package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const appVersion = "1.0"

// Popular public trackers, also asked for public torrents so we see more of the swarm.
// Put a trackers.txt next to the exe (one URL per line) to replace this list.
var defaultExtraTrackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://open.stealth.si:80/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://exodus.desync.com:6969/announce",
	"udp://explodie.org:6969/announce",
	"udp://tracker.dler.org:6969/announce",
	"udp://opentracker.io:6969/announce",
}

func loadExtraTrackers() []string {
	if exe, err := os.Executable(); err == nil {
		if data, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "trackers.txt")); err == nil {
			var out []string
			for _, l := range strings.Split(string(data), "\n") {
				l = strings.TrimSpace(l)
				if l != "" && !strings.HasPrefix(l, "#") {
					out = append(out, l)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return defaultExtraTrackers
}

// ---------- turning input into torrents ----------

type job struct {
	t     *Torrent
	err   error
	label string
}

// splitLine turns one line of input into tokens: magnet links, info hashes, or
// paths (which Windows wraps in quotes when they contain spaces).
func splitLine(line string) []string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil
	}
	if _, err := os.Stat(strings.Trim(line, `"'`)); err == nil {
		return []string{line}
	}
	low := strings.ToLower(line)
	if i := strings.Index(low, "magnet:?"); i >= 0 {
		out := tokenize(line[:i])
		rest := line[i:]
		for {
			j := strings.Index(strings.ToLower(rest[1:]), "magnet:?")
			if j < 0 {
				out = append(out, cleanTok(rest))
				break
			}
			out = append(out, cleanTok(rest[:j+1]))
			rest = rest[j+1:]
		}
		return out
	}
	return tokenize(line)
}

func splitText(text string) []string {
	var toks []string
	for _, l := range strings.Split(text, "\n") {
		toks = append(toks, splitLine(l)...)
	}
	return toks
}

func cleanTok(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"',;`)
}

func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if t := cleanTok(cur.String()); t != "" && t != "&" {
			out = append(out, t)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
			flush()
		case quote == 0 && (r == '"' || r == '\''):
			flush()
			quote = r
		case quote == 0 && (r == ' ' || r == '\t'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// gatherJobs turns tokens (paths, folders, .txt lists, magnets, hashes) into jobs.
// lenient ignores tokens that aren't anything, as in pasted text.
func gatherJobs(tokens []string, lenient bool) []job {
	var jobs []job
	add := func(t *Torrent, err error, label string) {
		jobs = append(jobs, job{t: t, err: err, label: label})
	}
	var handle func(tok string, inList bool)
	handle = func(tok string, inList bool) {
		tok = cleanTok(tok)
		if tok == "" || strings.HasPrefix(tok, "#") {
			return
		}
		if strings.HasPrefix(strings.ToLower(tok), "magnet:") {
			t, err := parseMagnet(tok)
			add(t, err, shorten(tok, 60))
			return
		}
		fi, statErr := os.Stat(tok)
		if statErr != nil {
			if h, ok := decodeHash(tok); ok {
				add(hashOnlyTorrent(h, tok), nil, tok)
				return
			}
			if inList {
				return
			}
			add(nil, errors.New("not found: not a file, folder or magnet link"), shorten(tok, 60))
			return
		}
		if fi.IsDir() {
			found := 0
			filepath.WalkDir(tok, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".torrent") {
					found++
					handle(p, true)
				}
				return nil
			})
			if found == 0 {
				add(nil, errors.New("this folder has no .torrent files"), filepath.Base(tok))
			}
			return
		}
		ext := strings.ToLower(filepath.Ext(tok))
		if (ext == ".txt" || ext == ".magnet") && !inList {
			data, err := os.ReadFile(tok)
			if err != nil {
				add(nil, err, filepath.Base(tok))
				return
			}
			jobs = append(jobs, jobsFromFile(filepath.Base(tok), data)...)
			return
		}
		t, err := parseTorrentFile(tok)
		add(t, err, filepath.Base(tok))
	}
	for _, tok := range tokens {
		handle(tok, lenient)
	}
	return jobs
}

// jobsFromFile handles a file's contents (from drag and drop in the window).
func jobsFromFile(name string, data []byte) []job {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".txt" || ext == ".magnet" {
		var jobs []job
		for _, tok := range splitText(string(data)) {
			low := strings.ToLower(tok)
			if strings.HasPrefix(low, "magnet:") {
				t, err := parseMagnet(tok)
				jobs = append(jobs, job{t: t, err: err, label: shorten(tok, 60)})
			} else if h, ok := decodeHash(tok); ok {
				jobs = append(jobs, job{t: hashOnlyTorrent(h, tok)})
			}
		}
		if len(jobs) == 0 {
			return []job{{err: errors.New("no magnet links or info hashes in this text file"), label: name}}
		}
		return jobs
	}
	t, err := parseTorrentBytes(name, data)
	return []job{{t: t, err: err, label: name}}
}

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}

func humanSize(b int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	f := float64(b)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", b)
	}
	return fmt.Sprintf("%.2f %s", f, units[i])
}

func fmtInt(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out []byte
	for i := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}
