package pyjson

import (
	"encoding/json"
	"testing"
)

func TestDumpsMatchesPython(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		// Expected values are the output of Python 3.12's json.dumps on json.loads(in).
		{`{"b":1,"a":[true,null,1.5,"x"]}`, `{"b": 1, "a": [true, null, 1.5, "x"]}`},
		{`{"x":1e16,"y":1e-5,"z":0.30000000000000004,"u":"é\u2028<"}`, `{"x": 1e+16, "y": 1e-05, "z": 0.30000000000000004, "u": "\u00e9\u2028<"}`},
		{`{"a":{},"b":[],"c":{"d":[1,2]}}`, `{"a": {}, "b": [], "c": {"d": [1, 2]}}`},
		{`[5.0, 100000.0, 0.0001, -0, 1E2]`, `[5.0, 100000.0, 0.0001, 0, 100.0]`},
		{`"😀\t"`, `"\ud83d\ude00\t"`},
	}
	for _, c := range cases {
		got, err := Reformat([]byte(c.in))
		if err != nil || got != c.want {
			t.Errorf("Reformat(%s) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestFloatRepr(t *testing.T) {
	for f, want := range map[float64]string{30: "30.0", 1.5: "1.5", 3600: "3600.0", 1e16: "1e+16", 1e15: "1000000000000000.0", 1e-5: "1e-05", 0.0001: "0.0001", -2.5: "-2.5", 1.2345e-7: "1.2345e-07"} {
		if got := FloatRepr(f); got != want {
			t.Errorf("FloatRepr(%v) = %s, want %s", f, got, want)
		}
	}
	b, _ := json.Marshal(struct{ F Float }{5})
	if string(b) != `{"F":5.0}` {
		t.Errorf("Float marshals as %s", b)
	}
}

func TestStrAndRepr(t *testing.T) {
	cases := map[string]string{
		// Python: str(json.loads(text)).
		`"boom"`:  "boom",
		`null`:    "None",
		`true`:    "True",
		`5`:       "5",
		`2.0`:     "2.0",
		`["a",1]`: "['a', 1]",
		`{"a":1,"b":[true,null,1.5,"x'y"],"c":{}}`: `{'a': 1, 'b': [True, None, 1.5, "x'y"], 'c': {}}`,
	}
	for in, want := range cases {
		if got := Str(json.RawMessage(in)); got != want {
			t.Errorf("Str(%s) = %q, want %q", in, got, want)
		}
	}
	if got := ReprString("ZAMP_BASE_URL"); got != "'ZAMP_BASE_URL'" {
		t.Errorf("ReprString = %s", got)
	}
	if got := ReprString("a\nb\\"); got != `'a\nb\\'` {
		t.Errorf("ReprString = %s", got)
	}
}

func TestTruthyAndObject(t *testing.T) {
	for raw, want := range map[string]bool{
		`null`: false, `false`: false, `true`: true, `""`: false, `" "`: true, `0`: false, `0.00`: false, `-0`: false,
		`0e5`: false, `1e-9`: true, `[]`: false, `[ ]`: false, `[0]`: true, `{}`: false, `{ }`: false, `{"a": null}`: true, ``: false,
	} {
		if got := Truthy(json.RawMessage(raw)); got != want {
			t.Errorf("Truthy(%s) = %v, want %v", raw, got, want)
		}
	}
	if m := Object(json.RawMessage(` {"a": 1, "b": [2]} `)); len(m) != 2 || string(m["b"]) != `[2]` {
		t.Errorf("Object of an object: %v", m)
	}
	for _, raw := range []string{`[1]`, `"x"`, `null`, `5`, ``, `{"a"`} {
		if m := Object(json.RawMessage(raw)); m["a"] != nil {
			t.Errorf("Object(%s) = %v, want no members", raw, m)
		}
	}
}
