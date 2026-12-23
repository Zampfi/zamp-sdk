// Package pyjson writes JSON the way Python's json.dumps does, so text the Go SDK sends, prints or
// saves (request bodies, stdout markers, checkpoint files) is byte for byte what the Python SDK
// writes: ", " and ": " separators, every non-ASCII character escaped as \uXXXX, floats in
// Python's repr, and object keys in the order they arrive.
//
// It re-encodes JSON text, so a value keeps the key order it had when it was encoded: a struct
// its field order, a json.RawMessage the order of its text, a Go map sorted keys (Python keeps a
// dict's insertion order; a Go map has none).
package pyjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Dumps is json.dumps(v).
func Dumps(v any) (string, error) {
	raw, err := Marshal(v)
	if err != nil {
		return "", err
	}
	return Reformat(raw)
}

// Marshal is encoding/json without HTML escaping (Python escapes no '<', '>' or '&').
func Marshal(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Unmarshal is json.Unmarshal that reads a number in an untyped place as a json.Number, so that no
// digit is lost.
func Unmarshal(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("there is more after the JSON value")
	}
	return nil
}

// IsNull: raw, as Marshal wrote it or as the json package cut it out of a document, is null.
func IsNull(raw json.RawMessage) bool { return string(raw) == "null" }

// Reformat re-encodes JSON text with Python's json.dumps layout.
func Reformat(raw []byte) (string, error) { return reformat(raw, "") }

func reformat(raw []byte, newline string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var b strings.Builder
	if err := write(&b, dec, newline); err != nil {
		return "", err
	}
	return b.String(), nil
}

// write copies the next value. newline is the line break at the value's depth, its indent included;
// each level below adds two spaces, as json.dumps(v, indent=2) does. "" writes it all on one line.
func write(b *strings.Builder, dec *json.Decoder, newline string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		closer := byte('}')
		if t == '[' {
			closer = ']'
		}
		inner, separator := "", ", "
		if newline != "" {
			inner, separator = newline+"  ", ","
		}
		b.WriteByte(byte(t))
		empty := true
		for dec.More() {
			if !empty {
				b.WriteString(separator)
			}
			empty = false
			b.WriteString(inner)
			if t == '{' {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				b.WriteString(Quote(key.(string)))
				b.WriteString(": ")
			}
			if err := write(b, dec, inner); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		if !empty {
			b.WriteString(newline)
		}
		b.WriteByte(closer)
	case string:
		b.WriteString(Quote(t))
	case json.Number:
		b.WriteString(Number(string(t)))
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case nil:
		b.WriteString("null")
	default:
		return fmt.Errorf("pyjson: unexpected token %v", tok)
	}
	return nil
}

// Quote is a JSON string literal with ensure_ascii=True escaping.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || r > 0x7e:
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
				} else {
					fmt.Fprintf(&b, `\u%04x`, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Number is a JSON number as Python writes it after reading it: an integer as its digits, any
// number with a fraction or an exponent as a Python float repr ("1.0", "1e-05", "1e+16").
func Number(lit string) string {
	if !strings.ContainsAny(lit, ".eE") {
		if lit == "-0" {
			return "0"
		}
		return lit
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil && !math.IsInf(f, 0) {
		return lit
	}
	return FloatRepr(f)
}

// FloatRepr is Python's repr(float), but for infinity and NaN, which read as json.dumps writes them.
func FloatRepr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case math.IsNaN(f):
		return "NaN"
	}
	// Python writes an exponent below 1e-4 and from 1e16 up, in the form Go's 'e' also writes
	// (1e-05, 1.5e+16), and a plain decimal with at least one digit after the point otherwise.
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Float marshals as a Python float (5 -> 5.0): for the SDK's own float fields.
type Float float64

// MarshalJSON writes the Python float repr.
func (f Float) MarshalJSON() ([]byte, error) { return []byte(FloatRepr(float64(f))), nil }
