package main

import (
	"bytes"
	"errors"
	"sort"
	"strconv"
)

var errBencode = errors.New("invalid bencode data")

type bdec struct {
	b         []byte
	pos       int
	depth     int
	infoStart int
	infoEnd   int
}

// bdecodePrefix decodes one value at the start of b and reports how many bytes it used.
func bdecodePrefix(b []byte) (interface{}, int, error) {
	d := &bdec{b: b, infoStart: -1}
	v, err := d.value()
	return v, d.pos, err
}

func bdecode(b []byte) (interface{}, error) {
	v, _, err := bdecodePrefix(b)
	return v, err
}

// bdecodeTorrent decodes a .torrent file and also returns the exact bytes of its
// top-level "info" dictionary, which is what the info hash is computed from.
func bdecodeTorrent(b []byte) (map[string]interface{}, []byte, error) {
	d := &bdec{b: b, infoStart: -1}
	v, err := d.value()
	if err != nil {
		return nil, nil, err
	}
	m, ok := v.(map[string]interface{})
	if !ok {
		return nil, nil, errBencode
	}
	var raw []byte
	if d.infoStart >= 0 {
		raw = b[d.infoStart:d.infoEnd]
	}
	return m, raw, nil
}

func (d *bdec) value() (interface{}, error) {
	if d.pos >= len(d.b) || d.depth > 100 {
		return nil, errBencode
	}
	c := d.b[d.pos]
	switch {
	case c == 'i':
		end := bytes.IndexByte(d.b[d.pos+1:], 'e')
		if end < 0 {
			return nil, errBencode
		}
		n, err := strconv.ParseInt(string(d.b[d.pos+1:d.pos+1+end]), 10, 64)
		if err != nil {
			return nil, errBencode
		}
		d.pos += end + 2
		return n, nil
	case c == 'l':
		d.pos++
		d.depth++
		list := []interface{}{}
		for {
			if d.pos >= len(d.b) {
				return nil, errBencode
			}
			if d.b[d.pos] == 'e' {
				d.pos++
				break
			}
			v, err := d.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		d.depth--
		return list, nil
	case c == 'd':
		d.pos++
		d.depth++
		m := map[string]interface{}{}
		for {
			if d.pos >= len(d.b) {
				return nil, errBencode
			}
			if d.b[d.pos] == 'e' {
				d.pos++
				break
			}
			k, err := d.str()
			if err != nil {
				return nil, err
			}
			start := d.pos
			v, err := d.value()
			if err != nil {
				return nil, err
			}
			if d.depth == 1 && k == "info" && d.infoStart < 0 {
				d.infoStart, d.infoEnd = start, d.pos
			}
			m[k] = v
		}
		d.depth--
		return m, nil
	case c >= '0' && c <= '9':
		return d.str()
	}
	return nil, errBencode
}

func (d *bdec) str() (string, error) {
	colon := bytes.IndexByte(d.b[d.pos:], ':')
	if colon <= 0 || colon > 10 {
		return "", errBencode
	}
	n, err := strconv.Atoi(string(d.b[d.pos : d.pos+colon]))
	if err != nil || n < 0 {
		return "", errBencode
	}
	start := d.pos + colon + 1
	if n > len(d.b)-start {
		return "", errBencode
	}
	d.pos = start + n
	return string(d.b[start:d.pos]), nil
}

func bencode(v interface{}) []byte {
	var buf bytes.Buffer
	benc(&buf, v)
	return buf.Bytes()
}

func benc(w *bytes.Buffer, v interface{}) {
	switch x := v.(type) {
	case string:
		w.WriteString(strconv.Itoa(len(x)))
		w.WriteByte(':')
		w.WriteString(x)
	case []byte:
		w.WriteString(strconv.Itoa(len(x)))
		w.WriteByte(':')
		w.Write(x)
	case int:
		w.WriteByte('i')
		w.WriteString(strconv.Itoa(x))
		w.WriteByte('e')
	case int64:
		w.WriteByte('i')
		w.WriteString(strconv.FormatInt(x, 10))
		w.WriteByte('e')
	case []interface{}:
		w.WriteByte('l')
		for _, e := range x {
			benc(w, e)
		}
		w.WriteByte('e')
	case map[string]interface{}:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		w.WriteByte('d')
		for _, k := range keys {
			benc(w, k)
			benc(w, x[k])
		}
		w.WriteByte('e')
	}
}

func bstr(m map[string]interface{}, k string) (string, bool) {
	s, ok := m[k].(string)
	return s, ok
}

func bint(m map[string]interface{}, k string) (int64, bool) {
	n, ok := m[k].(int64)
	return n, ok
}

func bmap(m map[string]interface{}, k string) (map[string]interface{}, bool) {
	x, ok := m[k].(map[string]interface{})
	return x, ok
}

func blist(m map[string]interface{}, k string) ([]interface{}, bool) {
	x, ok := m[k].([]interface{})
	return x, ok
}
