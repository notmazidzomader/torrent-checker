package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Torrent is what we know about one torrent, from a .torrent file or a magnet link.
type Torrent struct {
	Input     string // the path or magnet the user gave
	FromFile  bool
	Name      string
	InfoHash  [20]byte
	Size      int64 // -1 = unknown
	NumFiles  int
	PieceLen  int64
	NumPieces int // 0 = unknown
	Trackers  []string
	Private   bool
	HasMeta   bool // we have the info dictionary (file list, pieces)
	V2Only    bool
	Raw       []byte // the original .torrent file, if we were given one
	InfoRaw   []byte // the raw info dictionary, once known
}

func (t *Torrent) Hex() string { return hex.EncodeToString(t.InfoHash[:]) }

func (t *Torrent) DisplayName() string {
	if t.Name != "" {
		return t.Name
	}
	if t.FromFile {
		return filepath.Base(t.Input)
	}
	return "magnet " + t.Hex()[:16] + "..."
}

func (t *Torrent) Magnet() string {
	s := "magnet:?xt=urn:btih:" + t.Hex()
	if t.Name != "" {
		s += "&dn=" + url.QueryEscape(t.Name)
	}
	if t.Size > 0 {
		s += "&xl=" + strconv.FormatInt(t.Size, 10)
	}
	for _, tr := range t.Trackers {
		s += "&tr=" + url.QueryEscape(tr)
	}
	return s
}

func (t *Torrent) addTracker(u string) {
	u = strings.TrimSpace(u)
	lu := strings.ToLower(u)
	if !(strings.HasPrefix(lu, "udp://") || strings.HasPrefix(lu, "http://") || strings.HasPrefix(lu, "https://")) {
		return
	}
	for _, x := range t.Trackers {
		if x == u {
			return
		}
	}
	t.Trackers = append(t.Trackers, u)
}

func parseTorrentFile(path string) (*Torrent, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() > 64<<20 {
		return nil, errors.New("file is too large to be a .torrent")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseTorrentBytes(path, data)
}

// parseTorrentBytes parses the contents of a .torrent file; name is shown to the user.
func parseTorrentBytes(name string, data []byte) (*Torrent, error) {
	if len(data) > 64<<20 {
		return nil, errors.New("file is too large to be a .torrent")
	}
	top, infoRaw, err := bdecodeTorrent(data)
	if err != nil || infoRaw == nil {
		return nil, errors.New("not a valid .torrent file (damaged or wrong file type)")
	}
	t := &Torrent{Input: name, FromFile: true, Size: -1, Raw: data}
	if err := t.applyInfo(infoRaw, true); err != nil {
		return nil, err
	}
	if s, ok := bstr(top, "announce"); ok {
		t.addTracker(s)
	}
	if l, ok := blist(top, "announce-list"); ok {
		for _, tier := range l {
			switch x := tier.(type) {
			case []interface{}:
				for _, e := range x {
					if s, ok := e.(string); ok {
						t.addTracker(s)
					}
				}
			case string:
				t.addTracker(x)
			}
		}
	}
	return t, nil
}

// applyInfo fills in name, size, file count and piece count from a raw info dictionary.
func (t *Torrent) applyInfo(raw []byte, setHash bool) error {
	v, err := bdecode(raw)
	if err != nil {
		return fmt.Errorf("damaged info section: %v", err)
	}
	info, ok := v.(map[string]interface{})
	if !ok {
		return errors.New("damaged info section")
	}
	name, _ := bstr(info, "name.utf-8")
	if name == "" {
		name, _ = bstr(info, "name")
	}
	if name != "" {
		t.Name = strings.ToValidUTF8(name, "?")
	}
	t.PieceLen, _ = bint(info, "piece length")
	pieces, hasPieces := bstr(info, "pieces")
	mv, _ := bint(info, "meta version")
	t.V2Only = mv == 2 && !hasPieces
	t.NumPieces = 0
	if hasPieces && len(pieces) > 0 && len(pieces)%20 == 0 {
		t.NumPieces = len(pieces) / 20
	}
	p, _ := bint(info, "private")
	t.Private = p == 1

	var size int64
	files := 0
	if l, ok := bint(info, "length"); ok {
		size, files = l, 1
	} else if fl, ok := blist(info, "files"); ok {
		for _, f := range fl {
			fm, ok := f.(map[string]interface{})
			if !ok {
				continue
			}
			if attr, _ := bstr(fm, "attr"); strings.Contains(attr, "p") {
				continue // padding file
			}
			l, _ := bint(fm, "length")
			size += l
			files++
		}
	} else if ft, ok := bmap(info, "file tree"); ok {
		size, files = walkFileTree(ft)
	}
	if files > 0 {
		t.Size, t.NumFiles = size, files
	}
	if setHash {
		if t.V2Only {
			h := sha256.Sum256(raw)
			copy(t.InfoHash[:], h[:20])
		} else {
			t.InfoHash = sha1.Sum(raw)
		}
	}
	t.HasMeta = true
	t.InfoRaw = raw
	return nil
}

// buildTorrentFile makes a .torrent file from a raw info dictionary (fetched
// from peers for a magnet link) so a torrent app can start without waiting.
func buildTorrentFile(info []byte, trackers []string) []byte {
	var b bytes.Buffer
	b.WriteByte('d')
	if len(trackers) > 0 {
		benc(&b, "announce")
		benc(&b, trackers[0])
		var tiers []interface{}
		for _, tr := range trackers {
			tiers = append(tiers, []interface{}{tr})
		}
		benc(&b, "announce-list")
		benc(&b, tiers)
	}
	benc(&b, "created by")
	benc(&b, "Torrent Checker "+appVersion)
	benc(&b, "info")
	b.Write(info) // written byte-for-byte so the info hash stays the same
	b.WriteByte('e')
	return b.Bytes()
}

func walkFileTree(m map[string]interface{}) (int64, int) {
	var size int64
	n := 0
	for k, v := range m {
		sub, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		if k == "" {
			if l, ok := bint(sub, "length"); ok {
				size += l
				n++
			}
			continue
		}
		s, c := walkFileTree(sub)
		size += s
		n += c
	}
	return size, n
}

// verifyMeta checks that metadata received from a peer really belongs to this torrent.
func (t *Torrent) verifyMeta(raw []byte) bool {
	h1 := sha1.Sum(raw)
	if bytes.Equal(h1[:], t.InfoHash[:]) {
		return true
	}
	h2 := sha256.Sum256(raw)
	return bytes.Equal(h2[:20], t.InfoHash[:])
}

func parseMagnet(s string) (*Torrent, error) {
	s = strings.TrimSpace(s)
	q := s
	if i := strings.IndexByte(s, '?'); i >= 0 {
		q = s[i+1:]
	}
	t := &Torrent{Input: s, Size: -1}
	gotHash, gotV2 := false, false
	var v2 [20]byte
	for _, part := range strings.Split(q, "&") {
		k, v, _ := strings.Cut(part, "=")
		k = strings.ToLower(k)
		switch {
		case strings.HasPrefix(k, "xt"):
			v = unesc(v, false)
			lv := strings.ToLower(v)
			if strings.HasPrefix(lv, "urn:btih:") {
				if h, ok := decodeHash(v[9:]); ok {
					t.InfoHash, gotHash = h, true
				}
			} else if strings.HasPrefix(lv, "urn:btmh:") && len(v) == 9+68 && strings.HasPrefix(lv[9:], "1220") {
				if b, err := hex.DecodeString(v[13:]); err == nil {
					copy(v2[:], b[:20])
					gotV2 = true
				}
			}
		case k == "dn" || strings.HasPrefix(k, "dn."):
			if t.Name == "" {
				t.Name = strings.ToValidUTF8(unesc(v, true), "?")
			}
		case k == "tr" || strings.HasPrefix(k, "tr."):
			t.addTracker(unesc(v, false))
		case k == "xl":
			if n, err := strconv.ParseInt(unesc(v, false), 10, 64); err == nil && n > 0 {
				t.Size = n
			}
		}
	}
	if !gotHash && gotV2 {
		t.InfoHash, gotHash, t.V2Only = v2, true, true
	}
	if !gotHash {
		return nil, errors.New("magnet link has no valid info hash")
	}
	return t, nil
}

func hashOnlyTorrent(h [20]byte, input string) *Torrent {
	return &Torrent{Input: input, InfoHash: h, Size: -1}
}

func unesc(v string, plusIsSpace bool) string {
	var r string
	var err error
	if plusIsSpace {
		r, err = url.QueryUnescape(v)
	} else {
		r, err = url.PathUnescape(v)
	}
	if err != nil {
		return v
	}
	return r
}

func decodeHash(s string) ([20]byte, bool) {
	var h [20]byte
	s = strings.TrimSpace(s)
	switch len(s) {
	case 40:
		b, err := hex.DecodeString(s)
		if err != nil {
			return h, false
		}
		copy(h[:], b)
		return h, true
	case 32:
		b, err := base32.StdEncoding.DecodeString(strings.ToUpper(s))
		if err != nil || len(b) != 20 {
			return h, false
		}
		copy(h[:], b)
		return h, true
	}
	return h, false
}
