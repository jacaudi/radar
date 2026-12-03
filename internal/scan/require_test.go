package scan

import "testing"

func TestParseRequire(t *testing.T) {
	cases := []struct {
		in string
		r  Require
		ok bool
	}{
		{"sweep", RequireSweep, true}, {"volume", RequireVolume, true},
		{"", "", false}, {"Sweep", "", false}, {" sweep", "", false}, {"both", "", false},
	}
	for _, c := range cases {
		if r, ok := ParseRequire(c.in); r != c.r || ok != c.ok {
			t.Errorf("ParseRequire(%q) = %q, %v; want %q, %v", c.in, r, ok, c.r, c.ok)
		}
	}
}

func TestRequirePasses(t *testing.T) {
	cases := []struct {
		r                  Require
		complete, spans360 bool
		want               bool
	}{
		{"", false, false, true}, {"", true, true, true},
		{RequireVolume, true, false, true}, {RequireVolume, false, true, false},
		{RequireSweep, false, true, true}, {RequireSweep, true, false, false},
		{Require("bogus"), true, true, false}, // fail closed
	}
	for _, c := range cases {
		if got := c.r.Passes(c.complete, c.spans360); got != c.want {
			t.Errorf("%q.Passes(%v, %v) = %v, want %v", c.r, c.complete, c.spans360, got, c.want)
		}
	}
}
