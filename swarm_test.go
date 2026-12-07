package main

// A fake BitTorrent world on localhost: UDP + HTTP trackers, a DHT node and peers
// (full seeds and partial peers that serve metadata). No real network needed.

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeTorrent struct {
	infoRaw []byte
	hash    [20]byte
	pieces  int
}

func makeTorrent(name string, pieces int) fakeTorrent {
	plen := 16384
	data := make([]byte, plen*pieces-123)
	for i := range data {
		data[i] = byte(rand.IntN(256))
	}
	var ph []byte
	for i := 0; i < pieces; i++ {
		end := min((i+1)*plen, len(data))
		h := sha1.Sum(data[i*plen : end])
		ph = append(ph, h[:]...)
	}
	// long-ish name so metadata spans 2 ut_metadata pieces in one test
	info := map[string]interface{}{"name": name, "piece length": plen, "length": int64(len(data)), "pieces": string(ph)}
	raw := bencode(info)
	return fakeTorrent{infoRaw: raw, hash: sha1.Sum(raw), pieces: pieces}
}

// fakePeer accepts connections and claims to have the given pieces.
func fakePeer(t *testing.T, ft fakeTorrent, have func(i int) bool, fast bool) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go servePeer(c, ft, have, fast)
		}
	}()
	return ln.Addr().String()
}

func servePeer(c net.Conn, ft fakeTorrent, have func(i int) bool, fast bool) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	hs := make([]byte, 68)
	if _, err := io.ReadFull(c, hs); err != nil {
		return
	}
	if string(hs[28:48]) != string(ft.hash[:]) {
		return
	}
	out := make([]byte, 68)
	out[0] = 19
	copy(out[1:20], "BitTorrent protocol")
	out[25] |= 0x10
	if fast {
		out[27] |= 0x04
	}
	copy(out[28:48], ft.hash[:])
	copy(out[48:68], "-FAKE0-000000000000")
	c.Write(out)
	ext := bencode(map[string]interface{}{"m": map[string]interface{}{"ut_metadata": 3}, "metadata_size": len(ft.infoRaw)})
	writeMsg(c, 20, append([]byte{0}, ext...))
	all := true
	for i := 0; i < ft.pieces; i++ {
		all = all && have(i)
	}
	if fast && all {
		c.Write([]byte{0, 0, 0, 1, 0x0E})
	} else {
		bf := make([]byte, (ft.pieces+7)/8)
		for i := 0; i < ft.pieces; i++ {
			if have(i) {
				bf[i/8] |= 0x80 >> (i % 8)
			}
		}
		writeMsg(c, 5, bf)
	}
	r := bufio.NewReader(c)
	for {
		var lb [4]byte
		if _, err := io.ReadFull(r, lb[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(lb[:])
		if n == 0 {
			continue
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(r, msg); err != nil {
			return
		}
		if msg[0] == 20 && len(msg) > 2 && msg[1] == 3 {
			v, _ := bdecode(msg[2:])
			m := v.(map[string]interface{})
			p, _ := bint(m, "piece")
			off := int(p) * 16384
			end := min(off+16384, len(ft.infoRaw))
			hdr := bencode(map[string]interface{}{"msg_type": 1, "piece": p, "total_size": len(ft.infoRaw)})
			pl := append([]byte{ourUTMetadataID}, hdr...)
			pl = append(pl, ft.infoRaw[off:end]...)
			writeMsg(c, 20, pl)
		}
	}
}

type swarmInfo struct {
	seeders, leechers, completed int
	peers                        []string
	later                        []string // only handed out from the 2nd announce on
}

type fakeTrackers struct {
	mu        sync.Mutex
	swarms    map[[20]byte]swarmInfo
	announces map[[20]byte]int
	udp       string
	http      string
}

func (f *fakeTrackers) get(h [20]byte) swarmInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.swarms[h]
}

func (f *fakeTrackers) announcePeers(h [20]byte) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.announces[h]++
	s := f.swarms[h]
	if f.announces[h] > 1 {
		return append(append([]string(nil), s.peers...), s.later...)
	}
	return s.peers
}

func (f *fakeTrackers) set(h [20]byte, s swarmInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swarms[h] = s
}

func compact(peers []string) []byte {
	var b []byte
	for _, p := range peers {
		host, port, _ := net.SplitHostPort(p)
		pn, _ := strconv.Atoi(port)
		b = append(b, net.ParseIP(host).To4()...)
		b = binary.BigEndian.AppendUint16(b, uint16(pn))
	}
	return b
}

func startTrackers(t *testing.T) *fakeTrackers {
	f := &fakeTrackers{swarms: map[[20]byte]swarmInfo{}, announces: map[[20]byte]int{}}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	f.udp = "udp://" + pc.LocalAddr().String() + "/announce"
	go func() {
		buf := make([]byte, 2048)
		be := binary.BigEndian
		for {
			n, a, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 16 {
				continue
			}
			action, tx := be.Uint32(buf[8:]), be.Uint32(buf[12:])
			var out []byte
			out = be.AppendUint32(out, action)
			out = be.AppendUint32(out, tx)
			switch action {
			case 0:
				out = be.AppendUint64(out, 12345)
			case 2:
				var h [20]byte
				copy(h[:], buf[16:36])
				s := f.get(h)
				out = be.AppendUint32(out, uint32(s.seeders))
				out = be.AppendUint32(out, uint32(s.completed))
				out = be.AppendUint32(out, uint32(s.leechers))
			case 1:
				var h [20]byte
				copy(h[:], buf[16:36])
				if be.Uint32(buf[80:]) == 3 {
					continue // stopped
				}
				s := f.get(h)
				out = be.AppendUint32(out, 1800)
				out = be.AppendUint32(out, uint32(s.leechers))
				out = be.AppendUint32(out, uint32(s.seeders))
				out = append(out, compact(f.announcePeers(h))...)
			}
			pc.WriteTo(out, a)
		}
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var h [20]byte
		copy(h[:], r.URL.Query().Get("info_hash"))
		s := f.get(h)
		if strings.HasSuffix(r.URL.Path, "/scrape") {
			w.Write(bencode(map[string]interface{}{"files": map[string]interface{}{string(h[:]): map[string]interface{}{
				"complete": s.seeders, "incomplete": s.leechers, "downloaded": s.completed}}}))
			return
		}
		w.Write(bencode(map[string]interface{}{"interval": 1800, "complete": s.seeders, "incomplete": s.leechers, "peers": string(compact(f.announcePeers(h)))}))
	}))
	t.Cleanup(srv.Close)
	f.http = srv.URL + "/announce"
	return f
}

// startDHT runs one DHT node that knows the peers of some hashes.
func startDHT(t *testing.T, known map[[20]byte][]string) string {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, a, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			v, err := bdecode(buf[:n])
			if err != nil {
				continue
			}
			m := v.(map[string]interface{})
			args, _ := bmap(m, "a")
			ihs, _ := bstr(args, "info_hash")
			var h [20]byte
			copy(h[:], ihs)
			r := map[string]interface{}{"id": strings.Repeat("N", 20), "token": "tok", "nodes": ""}
			if ps := known[h]; len(ps) > 0 {
				var vals []interface{}
				for _, p := range ps {
					vals = append(vals, string(compact([]string{p})))
				}
				r["values"] = vals
			}
			t, _ := bstr(m, "t")
			pc.WriteTo(bencode(map[string]interface{}{"t": t, "y": "r", "r": r}), a)
		}
	}()
	return pc.LocalAddr().String()
}

func writeTorrentFile(t *testing.T, dir, name string, ft fakeTorrent, trackers ...string) string {
	info, _ := bdecode(ft.infoRaw)
	var al []interface{}
	for _, tr := range trackers {
		al = append(al, []interface{}{tr})
	}
	top := map[string]interface{}{"info": info, "announce-list": al}
	if len(trackers) > 0 {
		top["announce"] = trackers[0]
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, bencode(top), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func testOpts() Options {
	o := defaultOptions()
	o.TrackerTimeout = 3 * time.Second
	o.DHTTime = 3 * time.Second
	o.ProbeTime = 6 * time.Second
	return o
}

func TestSwarmScenarios(t *testing.T) {
	tr := startTrackers(t)
	dir := t.TempDir()

	alive := makeTorrent("Alive Movie (2024) 1080p.mkv", 40)
	seed1 := fakePeer(t, alive, func(int) bool { return true }, true)  // have_all
	seed2 := fakePeer(t, alive, func(int) bool { return true }, false) // full bitfield
	half := fakePeer(t, alive, func(i int) bool { return i < 20 }, false)

	stuck := makeTorrent("Stuck.Album.FLAC", 10)
	part1 := fakePeer(t, stuck, func(i int) bool { return i < 3 }, false)
	part2 := fakePeer(t, stuck, func(i int) bool { return i >= 3 && i < 6 }, true)

	spread := makeTorrent("spread.iso", 8) // no full seed, but all pieces exist across 2 peers
	sp1 := fakePeer(t, spread, func(i int) bool { return i%2 == 0 }, false)
	sp2 := fakePeer(t, spread, func(i int) bool { return i%2 == 1 }, false)

	dead := makeTorrent("Dead.Thing.zip", 5)
	stale := makeTorrent("Stale.zip", 5) // trackers claim seeders, peers unreachable

	dhtOnly := makeTorrent("Only.In.DHT.pdf", 6)
	dhtSeed := fakePeer(t, dhtOnly, func(int) bool { return true }, true)

	// a closed port for "unreachable" peers
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := l.Addr().String()
	l.Close()

	tr.set(alive.hash, swarmInfo{seeders: 2, leechers: 1, completed: 99, peers: []string{seed1, seed2, half}})
	tr.set(stuck.hash, swarmInfo{seeders: 0, leechers: 2, completed: 4, peers: []string{part1, part2}})
	tr.set(spread.hash, swarmInfo{seeders: 0, leechers: 2, peers: []string{sp1, sp2}})
	tr.set(dead.hash, swarmInfo{})
	tr.set(stale.hash, swarmInfo{seeders: 5, peers: []string{closed}})

	dhtAddr := startDHT(t, map[[20]byte][]string{dhtOnly.hash: {dhtSeed}})
	dhtBootstrap = []string{dhtAddr}

	cases := []struct {
		name    string
		input   string
		verdict string
		check   func(r *Result) error
	}{
		{"torrent file, alive", writeTorrentFile(t, dir, "alive.torrent", alive, tr.udp, tr.http), vAlive, func(r *Result) error {
			if r.Seeds < 2 || r.Availability != 100 || r.TrackersOK != 2 || r.Seeders != 2 || r.Completed != 99 {
				return fmt.Errorf("seeds=%d avail=%v trackersOK=%d seeders=%d completed=%d", r.Seeds, r.Availability, r.TrackersOK, r.Seeders, r.Completed)
			}
			return nil
		}},
		{"magnet, metadata fetched", "magnet:?xt=urn:btih:" + hex.EncodeToString(alive.hash[:]) + "&tr=" + tr.udp, vAlive, func(r *Result) error {
			if !r.MetaFetched || r.T.Name != "Alive Movie (2024) 1080p.mkv" || r.T.Size != 40*16384-123 || r.T.NumPieces != 40 {
				return fmt.Errorf("meta=%v name=%q size=%d pieces=%d", r.MetaFetched, r.T.Name, r.T.Size, r.T.NumPieces)
			}
			return nil
		}},
		{"stuck at 60%", writeTorrentFile(t, dir, "stuck.torrent", stuck, tr.http), vStuck, func(r *Result) error {
			if r.Availability != 60 || r.Seeds != 0 {
				return fmt.Errorf("avail=%v seeds=%d", r.Availability, r.Seeds)
			}
			return nil
		}},
		{"spread across peers", writeTorrentFile(t, dir, "spread.torrent", spread, tr.udp), vAlive, func(r *Result) error {
			if r.Seeds != 0 || r.Availability != 100 {
				return fmt.Errorf("seeds=%d avail=%v", r.Seeds, r.Availability)
			}
			return nil
		}},
		{"dead", writeTorrentFile(t, dir, "dead.torrent", dead, tr.udp, tr.http), vDead, nil},
		{"stale tracker numbers", writeTorrentFile(t, dir, "stale.torrent", stale, tr.udp), vProbably, nil},
		{"magnet with no trackers, found via DHT (base32 hash)", "magnet:?xt=urn:btih:" + b32(dhtOnly.hash) + "&dn=x", vAlive, func(r *Result) error {
			if r.DHTPeers != 1 || r.T.Name != "Only.In.DHT.pdf" {
				return fmt.Errorf("dht=%d name=%q", r.DHTPeers, r.T.Name)
			}
			return nil
		}},
		{"dead tracker", writeTorrentFile(t, dir, "notracker.torrent", makeTorrent("x", 3), "udp://127.0.0.1:1/announce", "http://127.0.0.1:1/announce"), vDead, nil},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			jobs := gatherJobs([]string{c.input}, false)
			if len(jobs) != 1 || jobs[0].err != nil {
				t.Fatalf("parse: %+v", jobs)
			}
			var stages []string
			r := checkTorrent(context.Background(), jobs[0].t, testOpts(), func(p Progress) { stages = append(stages, p.Stage) })
			t.Logf("%s: %s / %s  avail=%v pieces=%q stages=%d", r.Label, r.Verdict, r.Reason, r.Availability, r.PieceMap, len(stages))
			if r.Verdict != c.verdict {
				t.Fatalf("verdict %s (%s), want %s", r.Verdict, r.Reason, c.verdict)
			}
			if c.check != nil {
				if err := c.check(r); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func b32(h [20]byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	var sb strings.Builder
	var bits, val uint
	for _, b := range h {
		val = val<<8 | uint(b)
		bits += 8
		for bits >= 5 {
			sb.WriteByte(alphabet[(val>>(bits-5))&31])
			bits -= 5
		}
	}
	return sb.String()
}

func TestInputParsing(t *testing.T) {
	dir := t.TempDir()
	ft := makeTorrent("a", 2)
	sub := filepath.Join(dir, "My Torrents")
	os.MkdirAll(sub, 0o755)
	p1 := writeTorrentFile(t, sub, "one file.torrent", ft)
	writeTorrentFile(t, sub, "dupe.torrent", ft)
	os.WriteFile(filepath.Join(sub, "junk.torrent"), []byte("hello"), 0o644)
	h := strings.Repeat("ab", 20)
	list := filepath.Join(dir, "list.txt")
	os.WriteFile(list, []byte("# my list\nmagnet:?xt=urn:btih:"+strings.Repeat("cd", 20)+"&dn=Test\r\n"+h+"\n\n"), 0o644)

	toks := splitLine(`"` + p1 + `" "` + list + `"`)
	if len(toks) != 2 {
		t.Fatalf("tokens %q", toks)
	}
	toks = splitLine("magnet:?xt=urn:btih:" + h + "&dn=A magnet:?xt=urn:btih:" + strings.Repeat("ef", 20))
	if len(toks) != 2 {
		t.Fatalf("magnet tokens %q", toks)
	}
	jobs := gatherJobs([]string{sub, list, "nope.torrent"}, false)
	var ok, bad int
	for _, j := range jobs {
		if j.err != nil {
			bad++
		} else {
			ok++
		}
	}
	// folder: 2 valid (same hash) + junk error; list: 2 magnets; nope: error
	if ok != 4 || bad != 2 {
		for _, j := range jobs {
			t.Logf("%+v", j)
		}
		t.Fatalf("ok=%d bad=%d", ok, bad)
	}
	m, err := parseMagnet("magnet:?xt=urn:btih:" + h + "&dn=Hello+World&xl=1234&tr=udp%3A%2F%2Ftracker.example%3A80%2Fannounce")
	if err != nil || m.Name != "Hello World" || m.Size != 1234 || len(m.Trackers) != 1 || m.Trackers[0] != "udp://tracker.example:80/announce" {
		t.Fatalf("%+v %v", m, err)
	}
	if su, ok := scrapeURL("http://t.example/announce.php?passkey=x"); !ok || su != "http://t.example/scrape.php?passkey=x" {
		t.Fatal(su)
	}
	if !looksComplete([]byte{0xFF, 0xFF, 0xE0}) || looksComplete([]byte{0xFF, 0xEF, 0xE0}) || looksComplete([]byte{0xFF, 0x00}) {
		t.Fatal("looksComplete")
	}
	if humanSize(1536) != "1.50 KB" || fmtInt(1234567) != "1,234,567" {
		t.Fatal("format")
	}
}

func TestAppFlow(t *testing.T) {
	tr := startTrackers(t)
	alive := makeTorrent("Flow.Test.mkv", 30)
	seed := fakePeer(t, alive, func(int) bool { return true }, false)
	tr.set(alive.hash, swarmInfo{seeders: 1, peers: []string{seed}})
	dhtBootstrap = []string{"127.0.0.1:1"}

	a := newApp()
	a.extra = nil
	a.settings.DHT = false
	data := bencode(map[string]interface{}{"announce": tr.udp, "info": mustDecode(alive.infoRaw)})
	jobs := jobsFromFile("flow.torrent", data)
	jobs = append(jobs, jobsFromFile("again.torrent", data)...)
	jobs = append(jobs, jobsFromFile("list.txt", []byte("hello\nmagnet:?xt=urn:btih:"+strings.Repeat("ab", 20)+"\n"))...)
	jobs = append(jobs, jobsFromFile("bad.torrent", []byte("x"))...)
	added, dupes, bad := a.addJobs(jobs)
	if added != 2 || dupes != 1 || bad != 1 {
		t.Fatalf("added=%d dupes=%d bad=%d", added, dupes, bad)
	}
	deadline := time.Now().Add(40 * time.Second)
	var v int64
	var sawLive bool
	for time.Now().Before(deadline) {
		s := a.state(context.Background(), v, 2*time.Second)
		v = s.Version
		for _, r := range s.Rows {
			if r.Status == "checking" && r.PieceMap != "" {
				sawLive = true
			}
		}
		all := map[int]*Row{}
		a.mu.Lock()
		for _, r := range a.rows {
			all[r.ID] = r
		}
		a.mu.Unlock()
		if all[1].Status == "done" && all[2].Status == "done" {
			if all[1].Verdict != vAlive || all[1].PieceMap != strings.Repeat("4", 30) {
				t.Fatalf("row1 %s %q", all[1].Verdict, all[1].PieceMap)
			}
			if all[2].Verdict != vUnknown && all[2].Verdict != vDead {
				t.Fatalf("row2 %s %s", all[2].Verdict, all[2].Reason)
			}
			csv := string(a.csvReport())
			if strings.Count(csv, "\n") != 4 || !strings.Contains(csv, "Flow.Test.mkv") {
				t.Fatal(csv)
			}
			t.Logf("live piece map seen during check: %v", sawLive)
			// pause/recheck/remove
			a.recheck([]int{1})
			a.setPaused(true)
			time.Sleep(300 * time.Millisecond)
			a.mu.Lock()
			st := a.byID[1].Status
			a.mu.Unlock()
			if st != "queued" {
				t.Fatalf("after pause status=%s", st)
			}
			a.remove([]int{1, 2, 3})
			if s := a.state(context.Background(), 0, 0); len(s.IDs) != 0 {
				t.Fatal("remove")
			}
			return
		}
	}
	t.Fatal("timed out")
}

func mustDecode(b []byte) interface{} {
	v, err := bdecode(b)
	if err != nil {
		panic(err)
	}
	return v
}

func TestSendToClient(t *testing.T) {
	ft := makeTorrent("Send Me: part 1/2?.mkv", 4)
	// .torrent built from fetched metadata keeps the same info hash
	built := buildTorrentFile(ft.infoRaw, []string{"udp://a.example:1/announce", "http://b.example/announce"})
	bt, err := parseTorrentBytes("x", built)
	if err != nil || bt.InfoHash != ft.hash || len(bt.Trackers) != 2 {
		t.Fatalf("built torrent: %v %x %v", err, bt.InfoHash, bt.Trackers)
	}
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	var opened []string
	openExternal = func(target string) error { opened = append(opened, target); return nil }
	defer func() { openExternal = platformOpen }()

	a := newApp()
	a.paused = true
	data := bencode(map[string]interface{}{"info": mustDecode(ft.infoRaw)})
	jobs := jobsFromFile("send.torrent", data)
	jobs = append(jobs, jobsFromFile("m.txt", []byte("magnet:?xt=urn:btih:"+strings.Repeat("ab", 20)+"&dn=Mag"))...)
	jobs = append(jobs, jobsFromFile("bad.torrent", []byte("nope"))...)
	a.addJobs(jobs)
	res := a.sendToClient([]int{1, 2, 3})
	if res.Sent != 2 || len(opened) != 2 {
		t.Fatalf("%+v %v", res, opened)
	}
	if !strings.HasSuffix(opened[0], ".torrent") || !strings.Contains(opened[0], "Send Me_ part 1_2_.mkv") {
		t.Fatalf("file target %q", opened[0])
	}
	b, _ := os.ReadFile(opened[0])
	if back, err := parseTorrentBytes("y", b); err != nil || back.InfoHash != ft.hash {
		t.Fatal("written .torrent differs")
	}
	if !strings.HasPrefix(opened[1], "magnet:?xt=urn:btih:abab") {
		t.Fatalf("magnet target %q", opened[1])
	}
	if !a.byID[1].Sent || !a.byID[2].Sent || a.byID[3].CanSend {
		t.Fatal("sent flags")
	}
	// no app installed
	openExternal = func(string) error { return errNoApp }
	if r := a.sendToClient([]int{1}); r.Sent != 0 || !strings.Contains(r.Message, "Default apps") {
		t.Fatalf("%+v", r)
	}
	long := "magnet:?xt=urn:btih:" + strings.Repeat("cd", 20)
	for i := 0; i < 60; i++ {
		long += fmt.Sprintf("&tr=udp%%3A%%2F%%2Ftracker%d.example.org%%3A6969%%2Fannounce", i)
	}
	if f := fitMagnet(long); len(f) > 2000 || !strings.Contains(f, strings.Repeat("cd", 20)) {
		t.Fatal("fitMagnet")
	}
	a.reset()
	if s := a.state(context.Background(), 0, 0); len(s.IDs) != 0 {
		t.Fatal("reset")
	}
}

// Peers that don't answer the first time, and peers that only show up when the
// trackers are asked again, are caught by the extra rounds.
func TestRetryRounds(t *testing.T) {
	tr := startTrackers(t)
	dhtBootstrap = []string{"127.0.0.1:1"}

	flaky := makeTorrent("Flaky.Seed.iso", 12)
	var mu sync.Mutex
	conns := 0
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns++
			n := conns
			mu.Unlock()
			if n == 1 {
				c.Close() // busy the first time
				continue
			}
			go servePeer(c, flaky, func(int) bool { return true }, false)
		}
	}()
	tr.set(flaky.hash, swarmInfo{seeders: 1, peers: []string{ln.Addr().String()}})

	late := makeTorrent("Late.Peers.iso", 12)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := l.Addr().String()
	l.Close()
	seed := fakePeer(t, late, func(int) bool { return true }, true)
	tr.set(late.hash, swarmInfo{seeders: 1, peers: []string{closed}, later: []string{seed}})

	o := testOpts()
	o.ProbeTime = 40 * time.Second
	o.DialTimeout, o.PeerTimeout = 2*time.Second, 5*time.Second
	for _, ft := range []fakeTorrent{flaky, late} {
		m := "magnet:?xt=urn:btih:" + hex.EncodeToString(ft.hash[:]) + "&tr=" + tr.udp
		jt, _ := parseMagnet(m)
		var stages []string
		r := checkTorrent(context.Background(), jt, o, func(p Progress) { stages = append(stages, p.Stage) })
		if r.Verdict != vAlive || r.Seeds != 1 {
			t.Fatalf("%s: %s %s seeds=%d", r.Label, r.Verdict, r.Reason, r.Seeds)
		}
		tried2 := false
		for _, s := range stages {
			if strings.Contains(s, "try 2") {
				tried2 = true
			}
		}
		if !tried2 || r.Duration > 25*time.Second {
			t.Fatalf("%s: second round=%v took %v", r.Label, tried2, r.Duration)
		}
		t.Logf("%s: %s in %v", r.Label, r.Reason, r.Duration.Round(time.Millisecond))
	}
}
