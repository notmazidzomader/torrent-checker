package main

// Runs the real app against a simulated swarm so the window can be tried in a
// browser (used for the README screenshots):
//
//	DEMO_DIR=/tmp/demo go test -run TestDemo -timeout 30m .

import (
	crand "crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fakeBig(name string, pieces int, length int64, private bool) fakeTorrent {
	ph := make([]byte, 20*pieces)
	crand.Read(ph)
	info := map[string]interface{}{"name": name, "piece length": int64(4 << 20), "length": length, "pieces": string(ph)}
	if private {
		info["private"] = 1
	}
	raw := bencode(info)
	return fakeTorrent{infoRaw: raw, hash: sha1.Sum(raw), pieces: pieces}
}

func slowPeer(t *testing.T, ft fakeTorrent, have func(int) bool, fast bool, delay time.Duration) string {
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
			go func() {
				time.Sleep(delay)
				servePeer(c, ft, have, fast)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestDemo(t *testing.T) {
	dir := os.Getenv("DEMO_DIR")
	if dir == "" {
		t.Skip("set DEMO_DIR to run the demo")
	}
	os.MkdirAll(dir, 0o755)
	tr := startTrackers(t)
	dly := func() time.Duration { return time.Duration(300+rand.IntN(2500)) * time.Millisecond }
	var magnets []string

	mk := func(file string, ft fakeTorrent, trackers ...string) {
		writeTorrentFile(t, dir, file, ft, trackers...)
	}

	// alive: several seeds plus partial peers, answering slowly
	ub := fakeBig("ubuntu-24.04.1-desktop-amd64.iso", 1400, 6114656256, false)
	var ps []string
	for i := 0; i < 5; i++ {
		ps = append(ps, slowPeer(t, ub, func(int) bool { return true }, i%2 == 0, dly()))
	}
	for i := 0; i < 14; i++ {
		cut := rand.IntN(1400)
		ps = append(ps, slowPeer(t, ub, func(p int) bool { return p < cut }, false, dly()))
	}
	tr.set(ub.hash, swarmInfo{seeders: 1204, leechers: 85, completed: 52031, peers: ps})
	mk("ubuntu-24.04.1-desktop-amd64.iso.torrent", ub, tr.udp, tr.http)

	// alive with no single seed
	db := fakeBig("debian-12.8.0-amd64-DVD-1", 960, 3994091520, false)
	ps = nil
	for k := 0; k < 4; k++ {
		k := k
		ps = append(ps, slowPeer(t, db, func(p int) bool { return p%4 == k || p%7 == 0 }, false, dly()))
	}
	tr.set(db.hash, swarmInfo{seeders: 0, leechers: 9, completed: 310, peers: ps})
	mk("debian-12.8.0-amd64-DVD-1.torrent", db, tr.udp)

	// stuck at ~62%
	nl := fakeBig("Night_of_the_Living_Dead_1968_1080p.mkv", 480, 2013265920, false)
	ps = nil
	for i := 0; i < 6; i++ {
		ps = append(ps, slowPeer(t, nl, func(p int) bool { return p < 300 && (p+i)%3 != 0 || p < 120 }, false, dly()))
	}
	tr.set(nl.hash, swarmInfo{seeders: 0, leechers: 6, completed: 41, peers: ps})
	mk("Night_of_the_Living_Dead_1968_1080p.mkv.torrent", nl, tr.http)

	// risky: trackers claim seeders, reachable peers only partial
	si := fakeBig("Sintel.2010.4K.mkv", 700, 2936012800, false)
	ps = []string{
		slowPeer(t, si, func(p int) bool { return p%2 == 0 && p < 500 }, false, dly()),
		slowPeer(t, si, func(p int) bool { return p < 200 }, false, dly()),
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	ps = append(ps, l.Addr().String())
	l.Close()
	tr.set(si.hash, swarmInfo{seeders: 3, leechers: 2, completed: 900, peers: ps})
	mk("Sintel.2010.4K.mkv.torrent", si, tr.udp, tr.http)

	// probably OK: stale tracker numbers, peers unreachable
	ar := fakeBig("archlinux-2024.12.01-x86_64.iso", 300, 1205862400, false)
	l, _ = net.Listen("tcp", "127.0.0.1:0")
	tr.set(ar.hash, swarmInfo{seeders: 37, leechers: 2, completed: 8100, peers: []string{l.Addr().String()}})
	l.Close()
	mk("archlinux-2024.12.01-x86_64.iso.torrent", ar, tr.udp)

	// dead
	fp := fakeBig("old-family-photos-2009", 90, 377487360, false)
	tr.set(fp.hash, swarmInfo{})
	mk("old-family-photos-2009.torrent", fp, tr.udp, tr.http)

	// private, tracker only
	pv := fakeBig("Lecture.Series.Complete.2019", 1200, 5100273664, true)
	tr.set(pv.hash, swarmInfo{seeders: 12, leechers: 1, completed: 340})
	mk("Lecture.Series.Complete.2019.torrent", pv, tr.http)

	// magnet (name read from peers)
	bb := fakeBig("Big_Buck_Bunny_1080p_surround.avi", 220, 928670754, false)
	ps = nil
	for i := 0; i < 3; i++ {
		ps = append(ps, slowPeer(t, bb, func(int) bool { return true }, true, dly()))
	}
	tr.set(bb.hash, swarmInfo{seeders: 41, leechers: 7, completed: 12000, peers: ps})
	magnets = append(magnets, "magnet:?xt=urn:btih:"+hex.EncodeToString(bb.hash[:])+"&tr="+tr.udp)

	os.WriteFile(filepath.Join(dir, "broken-download.torrent"), []byte("<html>404</html>"), 0o644)
	os.WriteFile(filepath.Join(dir, "magnets.txt"), []byte(fmt.Sprintln(magnets[0])), 0o644)

	dhtBootstrap = []string{"127.0.0.1:1"}
	logf, _ := os.Create(filepath.Join(dir, "sent.log"))
	openExternal = func(target string) error {
		fmt.Fprintln(logf, target)
		return nil
	}
	a := newApp()
	a.extra = nil
	a.settings.Patience = "normal"
	srv, err := startServer(a)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "url.txt"), []byte(srv.url()), 0o644)
	t.Log("demo at", srv.url())
	time.Sleep(25 * time.Minute)
}
