package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type TrackerResult struct {
	URL       string
	OK        bool
	Err       string
	Seeders   int64 // -1 = not reported
	Leechers  int64
	Completed int64
	Peers     []string
}

var httpClient = &http.Client{Timeout: 40 * time.Second}

var errNoResponse = errors.New("no response")

// queryTracker asks one tracker about the torrent. It always scrapes (seeders/leechers
// counts) and, when announce is true, also announces to get a list of peers to test.
func queryTracker(ctx context.Context, t *Torrent, tracker string, announce bool, peerID [20]byte) TrackerResult {
	r := TrackerResult{URL: tracker, Seeders: -1, Leechers: -1, Completed: -1}
	u, err := url.Parse(tracker)
	if err != nil {
		r.Err = "bad tracker URL"
		return r
	}
	switch strings.ToLower(u.Scheme) {
	case "udp":
		err = udpTracker(ctx, u, t, announce, peerID, &r)
	case "http", "https":
		err = httpTracker(ctx, tracker, t, announce, peerID, &r)
	default:
		err = errors.New("unsupported tracker type")
	}
	if err != nil && !r.OK {
		r.Err = shortErr(err)
	}
	return r
}

func shortErr(err error) string {
	var ne net.Error
	s := err.Error()
	switch {
	case errors.Is(err, errNoResponse), errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "no response"
	case strings.Contains(s, "no such host"), strings.Contains(s, "server misbehaving"):
		return "address not found (DNS)"
	case strings.Contains(s, "refused"):
		return "connection refused"
	case strings.Contains(s, "certificate"):
		return "TLS certificate problem"
	}
	if len(s) > 70 {
		s = s[:70] + "..."
	}
	return s
}

func leftBytes(t *Torrent) int64 {
	if t.Size > 0 {
		return t.Size
	}
	return 1 << 20
}

// ---------- UDP trackers (BEP 15) ----------

func udpTracker(ctx context.Context, u *url.URL, t *Torrent, announce bool, peerID [20]byte, r *TrackerResult) error {
	if u.Port() == "" {
		return errors.New("tracker URL has no port")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp4", u.Host)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()

	be := binary.BigEndian
	tx := rand.Uint32()
	req := make([]byte, 16)
	be.PutUint64(req[0:], 0x41727101980)
	be.PutUint32(req[8:], 0)
	be.PutUint32(req[12:], tx)
	resp, err := udpRoundTrip(ctx, conn, req, 0, tx)
	if err != nil {
		return err
	}
	if len(resp) < 16 {
		return errors.New("bad response")
	}
	connID := be.Uint64(resp[8:16])

	// scrape: seeders / completed / leechers
	tx = rand.Uint32()
	req = make([]byte, 36)
	be.PutUint64(req[0:], connID)
	be.PutUint32(req[8:], 2)
	be.PutUint32(req[12:], tx)
	copy(req[16:], t.InfoHash[:])
	resp, scrapeErr := udpRoundTrip(ctx, conn, req, 2, tx)
	if scrapeErr == nil && len(resp) >= 20 {
		r.Seeders = int64(be.Uint32(resp[8:]))
		r.Completed = int64(be.Uint32(resp[12:]))
		r.Leechers = int64(be.Uint32(resp[16:]))
		r.OK = true
	}
	if !announce {
		return scrapeErr
	}

	// announce: get peers
	tx = rand.Uint32()
	req = make([]byte, 98)
	be.PutUint64(req[0:], connID)
	be.PutUint32(req[8:], 1)
	be.PutUint32(req[12:], tx)
	copy(req[16:36], t.InfoHash[:])
	copy(req[36:56], peerID[:])
	be.PutUint64(req[64:], uint64(leftBytes(t)))
	be.PutUint32(req[88:], rand.Uint32())
	be.PutUint32(req[92:], 100)
	be.PutUint16(req[96:], 6881)
	resp, err = udpRoundTrip(ctx, conn, req, 1, tx)
	if err != nil {
		if r.OK {
			return nil
		}
		return err
	}
	if len(resp) >= 20 {
		le, se := int64(be.Uint32(resp[12:])), int64(be.Uint32(resp[16:]))
		r.Seeders = max(r.Seeders, se)
		r.Leechers = max(r.Leechers, le)
		r.OK = true
		r.Peers = append(r.Peers, compactPeers([]byte(resp[20:]), 6)...)
	}
	// Leave the swarm again so we don't stay listed as a fake peer.
	be.PutUint32(req[12:], rand.Uint32())
	be.PutUint32(req[80:], 3)
	conn.Write(req)
	return nil
}

func udpRoundTrip(ctx context.Context, conn net.Conn, req []byte, action, tx uint32) ([]byte, error) {
	buf := make([]byte, 8192)
	be := binary.BigEndian
	for attempt := 0; attempt < 8; attempt++ { // keeps retrying until the time allowed runs out
		if ctx.Err() != nil {
			return nil, errNoResponse
		}
		if _, err := conn.Write(req); err != nil {
			return nil, err
		}
		dl := time.Now().Add(time.Duration(min(2+attempt*2, 8)) * time.Second)
		if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
			dl = cd
		}
		conn.SetReadDeadline(dl)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break
				}
				return nil, err
			}
			if n < 8 || be.Uint32(buf[4:]) != tx {
				continue
			}
			act := be.Uint32(buf[0:])
			if act == 3 {
				return nil, fmt.Errorf("tracker says: %s", strings.TrimSpace(string(buf[8:n])))
			}
			if act != action {
				continue
			}
			out := make([]byte, n)
			copy(out, buf[:n])
			return out, nil
		}
	}
	return nil, errNoResponse
}

func compactPeers(b []byte, size int) []string {
	var out []string
	for i := 0; i+size <= len(b); i += size {
		ip := net.IP(append([]byte(nil), b[i:i+size-2]...))
		port := binary.BigEndian.Uint16(b[i+size-2:])
		if port == 0 || ip.IsUnspecified() {
			continue
		}
		out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(int(port))))
	}
	return out
}

// ---------- HTTP trackers ----------

func httpTracker(ctx context.Context, tracker string, t *Torrent, announce bool, peerID [20]byte, r *TrackerResult) error {
	var firstErr error
	if su, ok := scrapeURL(tracker); ok {
		body, err := httpGet(ctx, addParams(su, "info_hash="+escBytes(t.InfoHash[:])))
		if err != nil {
			firstErr = err
		} else if v, err := bdecode(body); err == nil {
			if m, ok := v.(map[string]interface{}); ok {
				if files, ok := bmap(m, "files"); ok {
					f, ok := bmap(files, string(t.InfoHash[:]))
					if !ok && len(files) == 1 {
						for _, x := range files {
							f, ok = x.(map[string]interface{})
						}
					}
					if ok {
						r.Seeders, r.Leechers, r.Completed = intOr(f, "complete"), intOr(f, "incomplete"), intOr(f, "downloaded")
						r.OK = true
					}
				}
				if fr, ok := bstr(m, "failure reason"); ok {
					firstErr = fmt.Errorf("tracker says: %s", fr)
				}
			}
		}
	}
	if !announce {
		if r.OK {
			return nil
		}
		if firstErr == nil {
			firstErr = errors.New("tracker doesn't support scrape")
		}
		return firstErr
	}

	params := "info_hash=" + escBytes(t.InfoHash[:]) +
		"&peer_id=" + escBytes(peerID[:]) +
		"&port=6881&uploaded=0&downloaded=0&left=" + strconv.FormatInt(leftBytes(t), 10) +
		"&compact=1&numwant=100&key=" + strconv.FormatUint(uint64(rand.Uint32()), 16)
	body, err := httpGet(ctx, addParams(tracker, params))
	if err != nil {
		if r.OK {
			return nil
		}
		return err
	}
	v, err := bdecode(body)
	m, ok := v.(map[string]interface{})
	if err != nil || !ok {
		if r.OK {
			return nil
		}
		return errors.New("tracker sent an unreadable reply")
	}
	if fr, ok := bstr(m, "failure reason"); ok {
		if r.OK {
			return nil
		}
		return fmt.Errorf("tracker says: %s", fr)
	}
	r.OK = true
	r.Seeders = max(r.Seeders, intOr(m, "complete"))
	r.Leechers = max(r.Leechers, intOr(m, "incomplete"))
	switch p := m["peers"].(type) {
	case string:
		r.Peers = append(r.Peers, compactPeers([]byte(p), 6)...)
	case []interface{}:
		for _, e := range p {
			if pm, ok := e.(map[string]interface{}); ok {
				ip, _ := bstr(pm, "ip")
				port, _ := bint(pm, "port")
				if ip != "" && port > 0 && port < 65536 {
					r.Peers = append(r.Peers, net.JoinHostPort(ip, strconv.Itoa(int(port))))
				}
			}
		}
	}
	if p6, ok := bstr(m, "peers6"); ok {
		r.Peers = append(r.Peers, compactPeers([]byte(p6), 18)...)
	}
	return nil
}

func intOr(m map[string]interface{}, k string) int64 {
	if n, ok := bint(m, k); ok {
		return n
	}
	return -1
}

func httpGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TorrentChecker/"+appVersion)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP error %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

func scrapeURL(a string) (string, bool) {
	base, query := a, ""
	if i := strings.IndexByte(a, '?'); i >= 0 {
		base, query = a[:i], a[i:]
	}
	j := strings.LastIndexByte(base, '/')
	if j < 0 || !strings.HasPrefix(base[j+1:], "announce") {
		return "", false
	}
	return base[:j+1] + "scrape" + base[j+1+len("announce"):] + query, true
}

func addParams(u, p string) string {
	if strings.Contains(u, "?") {
		return u + "&" + p
	}
	return u + "?" + p
}

func escBytes(b []byte) string {
	const hexd = "0123456789ABCDEF"
	var sb strings.Builder
	for _, c := range b {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('%')
			sb.WriteByte(hexd[c>>4])
			sb.WriteByte(hexd[c&15])
		}
	}
	return sb.String()
}
