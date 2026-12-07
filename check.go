package main

import (
	"context"
	crand "crypto/rand"
	"fmt"
	"sync"
	"time"
)

const (
	vAlive    = "ALIVE"
	vProbably = "PROBABLY"
	vUnknown  = "UNKNOWN"
	vRisky    = "RISKY"
	vStuck    = "STUCK"
	vDead     = "DEAD"
	vError    = "ERROR"
)

type Options struct {
	Quick          bool
	NoDHT          bool
	ExtraTrackers  []string
	TrackerTimeout time.Duration
	DHTTime        time.Duration
	ProbeTime      time.Duration
	DialTimeout    time.Duration
	PeerTimeout    time.Duration
	MaxProbe       int
	ProbeConc      int
	Workers        int
}

func defaultOptions() Options {
	o := Options{MaxProbe: 120, ProbeConc: 30, Workers: 4}
	applyPatience(&o, "thorough")
	return o
}

// Check time per torrent. Torrents that are clearly alive finish much sooner;
// the full time is only used while the answer is still unclear.
var patienceLevels = []string{"normal", "thorough", "max"}

func applyPatience(o *Options, level string) {
	switch level {
	case "normal": // about 1 minute
		o.TrackerTimeout, o.DHTTime, o.ProbeTime = 12*time.Second, 12*time.Second, 35*time.Second
		o.DialTimeout, o.PeerTimeout = 5*time.Second, 10*time.Second
	case "max": // about 4 minutes
		o.TrackerTimeout, o.DHTTime, o.ProbeTime = 30*time.Second, 40*time.Second, 200*time.Second
		o.DialTimeout, o.PeerTimeout = 8*time.Second, 20*time.Second
	default: // "thorough", about 2 minutes
		o.TrackerTimeout, o.DHTTime, o.ProbeTime = 20*time.Second, 25*time.Second, 90*time.Second
		o.DialTimeout, o.PeerTimeout = 6*time.Second, 15*time.Second
	}
}

type Result struct {
	T     *Torrent
	Label string
	Input string

	Trackers   []TrackerResult
	TrackersOK int
	Seeders    int64 // best figure any tracker gave, -1 = none
	Leechers   int64
	Completed  int64

	DHTPeers int // -1 = not searched / DHT unreachable
	DHTNote  string

	Probed       bool
	Tried        int
	Reachable    int
	Informed     int
	Seeds        int
	Availability float64 // -1 = unknown

	PieceMap string

	MetaFetched bool
	Quick       bool
	Verdict     string
	Reason      string
	Duration    time.Duration
}

// Progress is reported while a torrent is being checked.
type Progress struct {
	Stage    string
	Done     int
	Total    int
	PieceMap string
}

func checkTorrent(ctx context.Context, t *Torrent, o Options, prog func(Progress)) *Result {
	start := time.Now()
	if prog == nil {
		prog = func(Progress) {}
	}
	res := &Result{T: t, Input: t.Input, Seeders: -1, Leechers: -1, Completed: -1, DHTPeers: -1, Availability: -1, Quick: o.Quick}
	hadMeta := t.HasMeta

	var peerID [20]byte
	copy(peerID[:], "-TC0100-")
	crand.Read(peerID[8:])

	trackers := append([]string(nil), t.Trackers...)
	if !t.Private {
		seen := map[string]bool{}
		for _, x := range trackers {
			seen[x] = true
		}
		for _, x := range o.ExtraTrackers {
			if !seen[x] {
				trackers = append(trackers, x)
				seen[x] = true
			}
		}
	}
	if len(trackers) > 40 {
		trackers = trackers[:40]
	}

	switch {
	case t.Private || o.Quick || o.NoDHT:
		prog(Progress{Stage: "Asking trackers"})
	default:
		prog(Progress{Stage: "Asking trackers and searching the DHT"})
	}
	var mu sync.Mutex
	peerSet := map[string]bool{}
	var wg sync.WaitGroup
	tctx, tcancel := context.WithTimeout(ctx, o.TrackerTimeout)
	defer tcancel()
	res.Trackers = make([]TrackerResult, len(trackers))
	// Private torrents: scrape only. Announcing with your passkey from an unknown
	// client can get flagged by private trackers.
	announce := !t.Private
	for i, tr := range trackers {
		wg.Add(1)
		go func(i int, tr string) {
			defer wg.Done()
			r := queryTracker(tctx, t, tr, announce, peerID)
			res.Trackers[i] = r
			mu.Lock()
			for _, p := range r.Peers {
				peerSet[p] = true
			}
			mu.Unlock()
		}(i, tr)
	}
	if !t.Private && !o.NoDHT && !o.Quick {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dctx, cancel := context.WithTimeout(ctx, o.DHTTime)
			defer cancel()
			ps, _, err := dhtLookup(dctx, t.InfoHash, 300)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.DHTNote = "DHT unreachable"
				return
			}
			res.DHTPeers = len(ps)
			for _, p := range ps {
				peerSet[p] = true
			}
		}()
	}
	wg.Wait()

	for _, r := range res.Trackers {
		if !r.OK {
			continue
		}
		res.TrackersOK++
		res.Seeders = max(res.Seeders, r.Seeders)
		res.Leechers = max(res.Leechers, r.Leechers)
		res.Completed = max(res.Completed, r.Completed)
	}

	if !t.Private && !o.Quick && len(peerSet) > 0 {
		var okTrackers []string
		for _, r := range res.Trackers {
			if r.OK {
				okTrackers = append(okTrackers, r.URL)
			}
		}
		known := make([]string, 0, len(peerSet))
		for p := range peerSet {
			known = append(known, p)
		}
		pctx, cancel := context.WithTimeout(ctx, o.ProbeTime)
		deadline, _ := pctx.Deadline()
		pr := newProber(t, peerID, o.ProbeConc, o.DialTimeout, o.PeerTimeout)
		for round := 1; ; round++ {
			batch := pr.next(known, o.MaxProbe, 3)
			if len(batch) > 0 {
				stage := "Testing peers"
				if !t.HasMeta {
					stage = "Testing peers and reading the file list"
				}
				if round > 1 {
					stage += fmt.Sprintf(", try %d", round)
				}
				pr.round(pctx, batch, func(done, total int, pm string) {
					prog(Progress{Stage: stage, Done: done, Total: total, PieceMap: pm})
				})
			}
			if pr.conclusive() || pctx.Err() != nil || time.Until(deadline) < 15*time.Second {
				break
			}
			// Not sure yet: give the swarm a moment, then ask for fresh peers.
			prog(Progress{Stage: "Not sure yet, looking for more peers", PieceMap: pr.pieceMap()})
			select {
			case <-time.After(4 * time.Second):
			case <-pctx.Done():
			}
			added := 0
			for _, p := range refreshPeers(pctx, t, okTrackers, peerID, !o.NoDHT) {
				if !peerSet[p] {
					peerSet[p] = true
					known = append(known, p)
					added++
				}
			}
			if added == 0 && len(pr.next(known, 1, 3)) == 0 {
				break // nobody new to ask
			}
		}
		cancel()
		st := pr.stats()
		res.Probed = true
		res.Tried, res.Reachable, res.Informed, res.Seeds, res.Availability = st.Tried, st.Reachable, st.Informed, st.Seeds, st.Availability
		res.PieceMap = st.PieceMap
	}
	res.MetaFetched = !hadMeta && t.HasMeta
	res.Label = t.DisplayName()
	decide(res)
	res.Duration = time.Since(start)
	return res
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%s %s", fmtInt(n), one)
	}
	return fmt.Sprintf("%s %s", fmtInt(n), many)
}

// decide turns the measurements into a plain-language verdict.
func decide(r *Result) {
	t := r.T
	set := func(v, reason string) { r.Verdict, r.Reason = v, reason }
	switch {
	case t.Private:
		switch {
		case r.TrackersOK == 0:
			set(vUnknown, "Private torrent and its tracker didn't answer (only the tracker can be checked)")
		case r.Seeders > 0:
			set(vAlive, fmt.Sprintf("Private tracker reports %s", plural(r.Seeders, "seeder", "seeders")))
		case r.Seeders == 0:
			set(vDead, "Private tracker reports 0 seeders")
		default:
			set(vUnknown, "Private tracker answered but gave no seeder count")
		}

	case r.Informed > 0 && r.Availability >= 0:
		switch {
		case r.Seeds > 0:
			set(vAlive, fmt.Sprintf("Will download: %s the complete file", plural(int64(r.Seeds), "peer has", "peers have")))
		case r.Availability >= 100:
			set(vAlive, "Will download: no single full seed, but every piece exists among peers")
		case r.Seeders > 0:
			set(vRisky, fmt.Sprintf("Reachable peers only have %.1f%%; trackers list %s but none answered",
				r.Availability, plural(r.Seeders, "seeder", "seeders")))
		default:
			set(vStuck, fmt.Sprintf("Will get stuck: only %.1f%% of the data exists in the swarm right now", r.Availability))
		}

	case r.Seeds > 0:
		set(vAlive, fmt.Sprintf("Will download: %s the complete file", plural(int64(r.Seeds), "peer has", "peers have")))

	case r.Reachable > 0 && r.Seeders > 0:
		set(vProbably, fmt.Sprintf("Peers answered and trackers report %s", plural(r.Seeders, "seeder", "seeders")))

	case r.Reachable > 0:
		set(vRisky, "Peers answered, but no seeders are reported anywhere")

	case r.Seeders > 0 && r.Quick:
		set(vProbably, fmt.Sprintf("Trackers report %s (quick mode: peers not tested)", plural(r.Seeders, "seeder", "seeders")))

	case r.Seeders > 0:
		set(vProbably, fmt.Sprintf("Trackers report %s, but none answered from your network (count may be stale)",
			plural(r.Seeders, "seeder", "seeders")))

	case r.DHTPeers > 0 || r.Leechers > 0:
		n := int64(max(r.DHTPeers, 0))
		n = max(n, r.Leechers)
		set(vRisky, fmt.Sprintf("No seeders; %s waiting in the swarm, none reachable", plural(n, "peer", "peers")))

	case r.TrackersOK == 0 && r.DHTPeers < 0:
		if len(r.Trackers) == 0 && (r.Quick || r.DHTNote == "") {
			set(vUnknown, "No trackers to ask (magnet without trackers needs the DHT)")
		} else {
			set(vUnknown, "No tracker answered and the DHT couldn't be reached - check your internet/firewall")
		}

	case r.TrackersOK == 0 && r.DHTPeers == 0:
		set(vDead, "No tracker answered and nobody in the DHT has it")

	default:
		set(vDead, "0 seeders on every tracker and no peers anywhere")
	}
}

// refreshPeers asks the trackers that answered (and the DHT) again; busy swarms
// hand out a different set of peers each time.
func refreshPeers(ctx context.Context, t *Torrent, trackers []string, peerID [20]byte, useDHT bool) []string {
	rctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var mu sync.Mutex
	var out []string
	var wg sync.WaitGroup
	for _, tr := range trackers {
		wg.Add(1)
		go func(tr string) {
			defer wg.Done()
			r := queryTracker(rctx, t, tr, true, peerID)
			mu.Lock()
			out = append(out, r.Peers...)
			mu.Unlock()
		}(tr)
	}
	if useDHT {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps, _, _ := dhtLookup(rctx, t.InfoHash, 300)
			mu.Lock()
			out = append(out, ps...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}
