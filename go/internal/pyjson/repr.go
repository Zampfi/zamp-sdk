package pyjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// Str is a JSON value as the text an error message or a log block shows: a string as itself, null as
// None, true as True, a number as Number writes it, a list or an object as ['a', 1, {'k': None}].
func Str(raw json.RawMessage) string {
	v, ok := decode(raw)
	if !ok {
		return string(bytes.TrimSpace(raw))
	}
	if s, isStr := v.(string); isStr {
		return s
	}
	return repr(v)
}

// Display is a JSON value as text for a person to read: an object or a list as JSON indented by two
// spaces, anything else as Str gives it.
func Display(raw json.RawMessage) string {
	switch v, _ := decode(raw); v.(type) {
	case []any, *ordered:
		text, _ := reformat(raw, "\n") // decode has just read it
		return text
	}
	return Str(raw)
}

// ordered is a JSON object with its key order.
type ordered struct {
	keys   []string
	values map[string]any
}

func decode(raw json.RawMessage) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := readValue(dec)
	return v, err == nil
}

func readValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	if d == '[' {
		list := []any{}
		for dec.More() {
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	obj := &ordered{values: map[string]any{}}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		v, err := readValue(dec)
		if err != nil {
			return nil, err
		}
		key := k.(string)
		if _, seen := obj.values[key]; !seen {
			obj.keys = append(obj.keys, key)
		}
		obj.values[key] = v
	}
	_, err = dec.Token()
	return obj, err
}

func repr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return strings.Replace(Number(string(x)), "Infinity", "inf", 1) // JSON's word is not str()'s
	case string:
		return ReprString(x)
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = repr(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *ordered:
		parts := make([]string, len(x.keys))
		for i, k := range x.keys {
			parts[i] = ReprString(k) + ": " + repr(x.values[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprint(v)
}

// ReprString is s in quotes, with what cannot be printed escaped. The quotes are single, or double
// when s has a single quote in it and no double one.
func ReprString(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// Object is the members of raw when it is a JSON object, and nil when it is anything else.
func Object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

// Keys is the keys of a JSON object in the order they are written, and nil for anything else.
func Keys(raw json.RawMessage) []string {
	v, valid := decode(raw)
	if object, ok := v.(*ordered); valid && ok {
		return object.keys
	}
	return nil
}

// Truthy says whether a JSON value holds something: null, false, 0, "", [] and {} do not.
func Truthy(raw json.RawMessage) bool {
	v, _ := decode(raw)
	return TruthyValue(v)
}

// TruthyValue is Truthy of a value that Unmarshal has read.
func TruthyValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case *ordered:
		return len(x.keys) > 0
	}
	return false
}
