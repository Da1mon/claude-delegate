// Package setup installs delegate into Claude Desktop's config and checks its
// prerequisites. It edits JSON files keeping their key order, shows a diff
// before writing and backs every file up first.
package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

type member struct {
	key string
	val json.RawMessage
}

// parseObject reads a JSON object into its members, in file order. Empty
// input is an empty object.
func parseObject(b []byte) ([]member, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	var out []member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, ok := tok.(string)
		if !ok {
			return nil, errors.New("bad object key")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, member{k, v})
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after JSON object")
	}
	return out, nil
}

func encodeObject(ms []member) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(marshalString(m.key))
		b.WriteByte(':')
		b.Write(m.val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func marshalString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimRight(b.Bytes(), "\n")
}

// marshal encodes v without HTML escaping.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func find(ms []member, key string) int {
	for i, m := range ms {
		if m.key == key {
			return i
		}
	}
	return -1
}

// sameJSON compares values, ignoring key order and formatting.
func sameJSON(a, b []byte) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// mergeObject sets the given keys of the JSON object obj (in order, new
// keys at the end) and keeps the rest. A non-object obj is replaced.
func mergeObject(obj json.RawMessage, set []member) json.RawMessage {
	ms, err := parseObject(obj)
	if err != nil {
		ms = nil
	}
	for _, m := range set {
		if i := find(ms, m.key); i >= 0 {
			ms[i].val = m.val
		} else {
			ms = append(ms, m)
		}
	}
	return encodeObject(ms)
}

// setNested sets doc[key][sub] = val, or deletes it when val is nil (and then
// drops doc[key] if it became empty). Other keys keep their order and values.
// It returns the new document, formatted like the old one, and whether
// anything changed.
func setNested(doc []byte, key, sub string, val json.RawMessage) ([]byte, bool, error) {
	top, err := parseObject(doc)
	if err != nil {
		return nil, false, err
	}
	i := find(top, key)
	var inner []member
	if i >= 0 {
		if inner, err = parseObject(top[i].val); err != nil {
			return nil, false, fmt.Errorf("%q: %w", key, err)
		}
	}
	j := find(inner, sub)
	switch {
	case val == nil && j < 0:
		return doc, false, nil
	case val == nil:
		inner = append(inner[:j], inner[j+1:]...)
	case j >= 0 && sameJSON(inner[j].val, val):
		return doc, false, nil
	case j >= 0:
		inner[j].val = val
	default:
		inner = append(inner, member{sub, val})
	}
	switch {
	case len(inner) == 0 && i >= 0:
		top = append(top[:i], top[i+1:]...)
	case i >= 0:
		top[i].val = encodeObject(inner)
	default:
		top = append(top, member{key, encodeObject(inner)})
	}
	return format(encodeObject(top), doc), true, nil
}

// getNested returns doc[key][sub], or nil.
func getNested(doc []byte, key, sub string) json.RawMessage {
	top, err := parseObject(doc)
	if err != nil {
		return nil
	}
	i := find(top, key)
	if i < 0 {
		return nil
	}
	inner, err := parseObject(top[i].val)
	if err != nil {
		return nil
	}
	if j := find(inner, sub); j >= 0 {
		return inner[j].val
	}
	return nil
}

// format indents compact JSON with the indent the old document used and
// keeps whether it ended with a newline (new files get one).
func format(compact, old []byte) []byte {
	var b bytes.Buffer
	_ = json.Indent(&b, compact, "", detectIndent(old))
	if len(bytes.TrimSpace(old)) == 0 || bytes.HasSuffix(old, []byte("\n")) {
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func detectIndent(doc []byte) string {
	for _, line := range strings.Split(string(doc), "\n")[1:] {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != "" && len(trimmed) < len(line) {
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// getKey returns obj[key], or nil.
func getKey(obj json.RawMessage, key string) json.RawMessage {
	ms, err := parseObject(obj)
	if err != nil {
		return nil
	}
	if i := find(ms, key); i >= 0 {
		return ms[i].val
	}
	return nil
}
