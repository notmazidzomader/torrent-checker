package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"sync"
	"time"
)

// peerReport is what one peer told us.
type peerReport struct {
	addr      string
	reachable bool // completed a BitTorrent handshake for this torrent
	informed  bool // told us which pieces it has
	haveAll   bool
	haveNone  bool
	bitfield  []byte
	haves     []uint32
}

// metaStore shares metadata fetched from any peer (needed for magnet links).
type metaStore struct {
	mu sync.Mutex
	t  *Torrent
}

func (m *metaStore) need() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.t.HasMeta
}

func (m *metaStore) numPieces() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.t.NumPieces
}

func (m *metaStore) offer(raw []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.t.HasMeta {
		return true
	}
	if !m.t.verifyMeta(raw) {
		return false
	}
	return m.t.applyInfo(raw, false) == nil
}

type metaFetch struct {
	size, pieces, n int
	data            []byte
	got             []bool
}

func newMetaFetch(size int) *metaFetch {
	p := (size + 16383) / 16384
	return &metaFetch{size: size, pieces: p, data: make([]byte, size), got: make([]bool, p)}
}

func (m *metaFetch) put(i int, b []byte) {
	if i < 0 || i >= m.pieces || m.got[i] {
		return
	}
	off := i * 16384
	want := min(16384, m.size-off)
	if len(b) < want {
		return
	}
	copy(m.data[off:off+want], b[:want])
	m.got[i] = true
	m.n++
}

const ourUTMetadataID = 1

func writeMsg(w io.Writer, id byte, payload []byte) error {
	b := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(b, uint32(1+len(payload)))
	b[4] = id
	copy(b[5:], payload)
	_, err := w.Write(b)
	return err
}

// probePeer connects to one peer, does the BitTorrent handshake and listens for what
// pieces it has. It never downloads file data; it only fetches the small metadata
// (file list) when we came from a magnet link.
func probePeer(ctx context.Context, addr string, ih [20]byte, peerID [20]byte, ms *metaStore, dialT, peerT time.Duration) peerReport {
	rep := peerReport{addr: addr}
	d := net.Dialer{Timeout: dialT}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return rep
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	hard := time.Now().Add(peerT)
	if cd, ok := ctx.Deadline(); ok && cd.Before(hard) {
		hard = cd
	}
	conn.SetDeadline(hard)

	hs := make([]byte, 68)
	hs[0] = 19
	copy(hs[1:20], "BitTorrent protocol")
	hs[25] |= 0x10 // extension protocol (BEP 10)
	hs[27] |= 0x04 // fast extension (BEP 6): have_all / have_none
	copy(hs[28:48], ih[:])
	copy(hs[48:68], peerID[:])
	if _, err := conn.Write(hs); err != nil {
		return rep
	}
	resp := make([]byte, 68)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return rep
	}
	if resp[0] != 19 || string(resp[1:20]) != "BitTorrent protocol" || !bytes.Equal(resp[28:48], ih[:]) {
		return rep
	}
	rep.reachable = true
	hsAt := time.Now()
	if resp[27]&0x04 != 0 {
		conn.Write([]byte{0, 0, 0, 1, 0x0F}) // have_none: we have nothing
	}
	if resp[25]&0x10 != 0 {
		payload := bencode(map[string]interface{}{
			"m": map[string]interface{}{"ut_metadata": ourUTMetadataID},
			"v": "TorrentChecker " + appVersion,
		})
		writeMsg(conn, 20, append([]byte{0}, payload...))
	}

	r := bufio.NewReaderSize(conn, 64<<10)
	var meta *metaFetch
	var statusAt time.Time
	setStatus := func() {
		rep.informed = true
		if statusAt.IsZero() {
			statusAt = time.Now()
		}
	}
	for {
		dl := hard
		if !(meta != nil && ms.need()) {
			soft := hsAt.Add(min(peerT/2, 8*time.Second))
			if !statusAt.IsZero() {
				soft = statusAt.Add(1500 * time.Millisecond) // catch "have" messages after a lazy bitfield
			}
			if soft.Before(dl) {
				dl = soft
			}
		}
		conn.SetReadDeadline(dl)
		var lb [4]byte
		if _, err := io.ReadFull(r, lb[:]); err != nil {
			break
		}
		n := binary.BigEndian.Uint32(lb[:])
		if n == 0 {
			continue
		}
		if n > 4<<20 {
			break
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(r, msg); err != nil {
			break
		}
		switch msg[0] {
		case 5: // bitfield
			rep.bitfield = msg[1:]
			setStatus()
		case 4: // have
			if len(msg) >= 5 {
				rep.haves = append(rep.haves, binary.BigEndian.Uint32(msg[1:]))
				setStatus()
			}
		case 0x0E:
			rep.haveAll = true
			setStatus()
		case 0x0F:
			rep.haveNone = true
			setStatus()
		case 20: // extended
			if len(msg) < 2 {
				continue
			}
			if msg[1] == 0 {
				v, _, err := bdecodePrefix(msg[2:])
				hm, ok := v.(map[string]interface{})
				if err != nil || !ok {
					continue
				}
				mm, _ := bmap(hm, "m")
				utm, _ := bint(mm, "ut_metadata")
				size, _ := bint(hm, "metadata_size")
				if meta == nil && utm > 0 && utm < 256 && size > 0 && size < 16<<20 && ms.need() {
					meta = newMetaFetch(int(size))
					for i := 0; i < meta.pieces; i++ {
						req := bencode(map[string]interface{}{"msg_type": 0, "piece": i})
						writeMsg(conn, 20, append([]byte{byte(utm)}, req...))
					}
				}
			} else if msg[1] == ourUTMetadataID && meta != nil {
				v, used, err := bdecodePrefix(msg[2:])
				hm, ok := v.(map[string]interface{})
				if err != nil || !ok {
					continue
				}
				mt, _ := bint(hm, "msg_type")
				pc, _ := bint(hm, "piece")
				switch mt {
				case 1:
					meta.put(int(pc), msg[2+used:])
					if meta.n == meta.pieces {
						ms.offer(meta.data)
						meta = nil
					}
				case 2:
					meta = nil // peer refused
				}
			}
		}
	}
	return rep
}

type probeStats struct {
	Tried, Reachable, Informed, Seeds int
	Availability                      float64 // percent, -1 = unknown
	PieceMap                          string  // availability per cell, '0' (none) .. '4' (all)
}

// prober tests peers over one or more rounds and remembers the best answer
// from each peer, so slow or busy peers get more than one chance.
type prober struct {
	t       *Torrent
	ms      *metaStore
	peerID  [20]byte
	conc    int
	dialT   time.Duration
	peerT   time.Duration
	reports map[string]peerReport
	tries   map[string]int
	union   []bool
	pending []peerReport // answers that came before we knew the piece count
}

func newProber(t *Torrent, peerID [20]byte, conc int, dialT, peerT time.Duration) *prober {
	return &prober{t: t, ms: &metaStore{t: t}, peerID: peerID, conc: conc, dialT: dialT, peerT: peerT,
		reports: map[string]peerReport{}, tries: map[string]int{}}
}

func repRank(r peerReport) int {
	switch {
	case r.informed:
		return 2
	case r.reachable:
		return 1
	}
	return 0
}

func (p *prober) merge(rep peerReport) {
	p.tries[rep.addr]++
	if old, ok := p.reports[rep.addr]; !ok || repRank(rep) >= repRank(old) {
		p.reports[rep.addr] = rep
	}
	if rep.informed {
		p.pending = append(p.pending, rep)
	}
	if np := p.ms.numPieces(); np > 0 {
		if p.union == nil {
			p.union = make([]bool, np)
		}
		for _, r := range p.pending {
			foldInto(p.union, r)
		}
		p.pending = nil
	}
}

func (p *prober) seeds() int {
	np := p.ms.numPieces()
	n := 0
	for _, r := range p.reports {
		if !r.informed {
			continue
		}
		if r.haveAll {
			n++
		} else if np > 0 {
			c := 0
			for _, h := range pieceSet(r, np) {
				if h {
					c++
				}
			}
			if c == np {
				n++
			}
		} else if looksComplete(r.bitfield) {
			n++
		}
	}
	return n
}

func (p *prober) availableAll() bool {
	if p.union == nil {
		return false
	}
	for _, h := range p.union {
		if !h {
			return false
		}
	}
	return true
}

// conclusive: we have the file list and the complete file exists somewhere.
func (p *prober) conclusive() bool {
	return !p.ms.need() && (p.seeds() > 0 || p.availableAll())
}

func (p *prober) pieceMap() string { return pieceMap(p.union, 48) }

// next picks peers worth trying: new ones first, then ones that haven't
// told us what they have yet (up to maxTries attempts each).
func (p *prober) next(known []string, limit, maxTries int) []string {
	var fresh, retry []string
	for _, a := range known {
		n := p.tries[a]
		switch {
		case n == 0:
			fresh = append(fresh, a)
		case n < maxTries && !p.reports[a].informed:
			retry = append(retry, a)
		}
	}
	rand.Shuffle(len(fresh), func(i, j int) { fresh[i], fresh[j] = fresh[j], fresh[i] })
	out := append(fresh, retry...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// round tests the given peers in parallel. prog (may be nil) is called as
// peers answer, with a live piece map.
func (p *prober) round(ctx context.Context, peers []string, prog func(done, total int, pieceMap string)) {
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan string)
	results := make(chan peerReport, len(peers))
	var wg sync.WaitGroup
	for w := 0; w < p.conc && w < len(peers); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for a := range jobs {
				results <- probePeer(pctx, a, p.t.InfoHash, p.peerID, p.ms, p.dialT, p.peerT)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, a := range peers {
			select {
			case jobs <- a:
			case <-pctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	if prog != nil {
		prog(0, len(peers), p.pieceMap())
	}
	done := 0
	for rep := range results {
		done++
		p.merge(rep)
		if !p.ms.need() && p.seeds() >= 3 {
			cancel() // clearly alive, no need to keep going
		}
		if prog != nil {
			prog(done, len(peers), p.pieceMap())
		}
	}
}

func (p *prober) stats() probeStats {
	st := probeStats{Tried: len(p.tries), Availability: -1, Seeds: p.seeds()}
	for _, r := range p.reports {
		if r.reachable {
			st.Reachable++
		}
		if r.informed {
			st.Informed++
		}
	}
	if p.union != nil && st.Informed > 0 {
		c := 0
		for _, h := range p.union {
			if h {
				c++
			}
		}
		st.Availability = math.Floor(float64(c)*1000/float64(len(p.union))) / 10
		st.PieceMap = p.pieceMap()
	}
	return st
}

// probeSwarm runs a single round over the given peers (used by tests and simple callers).
func probeSwarm(ctx context.Context, t *Torrent, peers []string, peerID [20]byte, maxPeers, conc int, prog func(done, total int, pieceMap string)) probeStats {
	p := newProber(t, peerID, conc, 4*time.Second, 9*time.Second)
	p.round(ctx, p.next(peers, maxPeers, 1), prog)
	return p.stats()
}

func foldInto(union []bool, rep peerReport) {
	if !rep.reachable || !rep.informed {
		return
	}
	if rep.haveAll {
		for i := range union {
			union[i] = true
		}
		return
	}
	for i, h := range pieceSet(rep, len(union)) {
		if h {
			union[i] = true
		}
	}
}

// pieceMap squeezes the availability of every piece into a short string, one
// character per cell: '0' none of the cell's pieces exist ... '4' all of them do.
func pieceMap(union []bool, cells int) string {
	np := len(union)
	if np == 0 {
		return ""
	}
	if np < cells {
		cells = np
	}
	out := make([]byte, cells)
	for i := 0; i < cells; i++ {
		a, b := i*np/cells, (i+1)*np/cells
		c := 0
		for _, h := range union[a:b] {
			if h {
				c++
			}
		}
		lvl := c * 4 / (b - a)
		if c > 0 && lvl == 0 {
			lvl = 1
		}
		if c < b-a && lvl == 4 {
			lvl = 3
		}
		out[i] = byte('0' + lvl)
	}
	return string(out)
}

func pieceSet(rep peerReport, np int) []bool {
	have := make([]bool, np)
	if len(rep.bitfield) == (np+7)/8 {
		for i := 0; i < np; i++ {
			if rep.bitfield[i/8]&(0x80>>(i%8)) != 0 {
				have[i] = true
			}
		}
	}
	for _, h := range rep.haves {
		if int(h) < np {
			have[h] = true
		}
	}
	return have
}

// looksComplete guesses whether a bitfield is "all pieces" when we don't know the
// piece count: every byte 0xFF, last byte a run of leading 1 bits.
func looksComplete(bf []byte) bool {
	if len(bf) == 0 {
		return false
	}
	for _, b := range bf[:len(bf)-1] {
		if b != 0xFF {
			return false
		}
	}
	last := bf[len(bf)-1]
	inv := ^last
	return last&0x80 != 0 && inv&(inv+1) == 0
}
