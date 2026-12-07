package main

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"
)

var dhtBootstrap = []string{
	"router.bittorrent.com:6881",
	"dht.transmissionbt.com:6881",
	"router.utorrent.com:6881",
	"dht.libtorrent.org:25401",
	"dht.aelitis.com:6881",
}

type dhtCand struct {
	addr    *net.UDPAddr
	id      [20]byte
	hasID   bool
	queried bool
}

// dhtLookup searches the Mainline DHT for peers of the info hash (BEP 5 get_peers).
// It returns the peers found and how many DHT nodes answered.
func dhtLookup(ctx context.Context, target [20]byte, maxPeers int) ([]string, int, error) {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()

	var myID [20]byte
	crand.Read(myID[:])
	cands := map[string]*dhtCand{}
	inflight := map[string]time.Time{}
	peers := map[string]bool{}
	responded := 0
	var txn uint16

	send := func(a *net.UDPAddr) {
		txn++
		msg := bencode(map[string]interface{}{
			"t": string([]byte{byte(txn >> 8), byte(txn)}),
			"y": "q",
			"q": "get_peers",
			"a": map[string]interface{}{"id": string(myID[:]), "info_hash": string(target[:])},
		})
		if _, err := conn.WriteToUDP(msg, a); err == nil {
			inflight[a.String()] = time.Now()
		}
	}

	for _, a := range resolveAll(ctx, dhtBootstrap, 4*time.Second) {
		cands[a.String()] = &dhtCand{addr: a, queried: true}
		send(a)
	}
	if len(inflight) == 0 {
		return nil, 0, errors.New("could not reach the DHT")
	}

	closer := func(a, b *dhtCand) bool {
		for i := 0; i < 20; i++ {
			da, db := a.id[i]^target[i], b.id[i]^target[i]
			if da != db {
				return da < db
			}
		}
		return false
	}
	var sorted []*dhtCand
	dirty := true
	queries := len(inflight)
	buf := make([]byte, 8192)
	const alpha = 12

	for ctx.Err() == nil && len(peers) < maxPeers {
		now := time.Now()
		for k, ts := range inflight {
			if now.Sub(ts) > 2*time.Second {
				delete(inflight, k)
			}
		}
		if dirty {
			sorted = sorted[:0]
			for _, c := range cands {
				if c.hasID {
					sorted = append(sorted, c)
				}
			}
			sort.Slice(sorted, func(i, j int) bool { return closer(sorted[i], sorted[j]) })
			dirty = false
		}
		if len(inflight) == 0 {
			// Converged when the closest nodes we know have all been asked.
			pending := false
			for i := 0; i < len(sorted) && i < 16; i++ {
				if !sorted[i].queried {
					pending = true
					break
				}
			}
			if !pending {
				break
			}
		}
		for _, c := range sorted {
			if len(inflight) >= alpha || queries >= 600 {
				break
			}
			if !c.queried {
				c.queried = true
				send(c.addr)
				queries++
			}
		}
		if len(inflight) == 0 {
			break
		}
		dl := now.Add(250 * time.Millisecond)
		if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
			dl = cd
		}
		conn.SetReadDeadline(dl)
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			continue // e.g. ICMP unreachable on Windows; keep going
		}
		key := from.String()
		delete(inflight, key)
		v, err := bdecode(buf[:n])
		m, ok := v.(map[string]interface{})
		if err != nil || !ok {
			continue
		}
		if y, _ := bstr(m, "y"); y != "r" {
			continue
		}
		r, ok := bmap(m, "r")
		if !ok {
			continue
		}
		responded++
		if id, ok := bstr(r, "id"); ok && len(id) == 20 {
			if c, ok := cands[key]; ok && !c.hasID {
				copy(c.id[:], id)
				c.hasID = true
				dirty = true
			}
		}
		if nodes, ok := bstr(r, "nodes"); ok {
			nb := []byte(nodes)
			for i := 0; i+26 <= len(nb); i += 26 {
				port := int(binary.BigEndian.Uint16(nb[i+24:]))
				if port == 0 || len(cands) > 4000 || bytes.Equal(nb[i:i+20], myID[:]) {
					continue
				}
				a := &net.UDPAddr{IP: net.IP(append([]byte(nil), nb[i+20:i+24]...)), Port: port}
				k := a.String()
				if _, seen := cands[k]; seen {
					continue
				}
				c := &dhtCand{addr: a, hasID: true}
				copy(c.id[:], nb[i:i+20])
				cands[k] = c
				dirty = true
			}
		}
		if vals, ok := blist(r, "values"); ok {
			for _, x := range vals {
				if s, ok := x.(string); ok && len(s) == 6 {
					for _, p := range compactPeers([]byte(s), 6) {
						peers[p] = true
					}
				}
			}
		}
	}

	out := make([]string, 0, len(peers))
	for p := range peers {
		out = append(out, p)
	}
	return out, responded, nil
}

func resolveAll(ctx context.Context, hosts []string, timeout time.Duration) []*net.UDPAddr {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var mu sync.Mutex
	var out []*net.UDPAddr
	var wg sync.WaitGroup
	for _, h := range hosts {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			host, port, err := net.SplitHostPort(h)
			if err != nil {
				return
			}
			p, _ := strconv.Atoi(port)
			ips, err := net.DefaultResolver.LookupIP(rctx, "ip4", host)
			if err != nil {
				return
			}
			mu.Lock()
			for i, ip := range ips {
				if i >= 2 {
					break
				}
				out = append(out, &net.UDPAddr{IP: ip, Port: p})
			}
			mu.Unlock()
		}(h)
	}
	wg.Wait()
	return out
}
