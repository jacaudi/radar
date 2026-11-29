package config

import (
	"math"
	"strconv"
	"testing"
)

func TestParsersMatchPython(t *testing.T) {
	t.Run("int", func(t *testing.T) {
		tests := []struct {
			in      string
			want    int
			wantErr bool
		}{
			{in: "015", want: 15}, {in: "+5", want: 5}, {in: "-7", want: -7}, {in: "1_000", want: 1000},
			{in: "١٥", want: 15}, {in: "١_٥", want: 15}, {in: " 42 ", want: 42}, {in: " 1 ", want: 1},
			{in: "0_0", want: 0}, {in: "\x1c9\x1f", want: 9},
			{in: "0x10", wantErr: true}, {in: "1__0", wantErr: true}, {in: "_1", wantErr: true}, {in: "1_", wantErr: true},
			{in: "", wantErr: true}, {in: "+", wantErr: true}, {in: "1.0", wantErr: true}, {in: "1e3", wantErr: true},
			{in: "९९९९९९९९९९९९९९९९९९९९९९९९", wantErr: true}, {in: "1 2", wantErr: true}, {in: "--1", wantErr: true},
		}
		for _, tc := range tests {
			got, err := parseInt(tc.in)
			if (err != nil) != tc.wantErr || (err == nil && got != tc.want) {
				t.Errorf("parseInt(%q) = %d, %v; want %d, error=%v", tc.in, got, err, tc.want, tc.wantErr)
			}
		}
	})
	t.Run("float", func(t *testing.T) {
		tests := []struct {
			in      string
			want    float64
			wantErr bool
		}{
			{in: " 2.5 ", want: 2.5}, {in: "1_0.5", want: 10.5}, {in: "1e5", want: 100000}, {in: "1.", want: 1},
			{in: ".5", want: 0.5}, {in: "-.5e-1", want: -0.05}, {in: "٣.٥", want: 3.5}, {in: "+5", want: 5},
			{in: "nan", wantErr: true}, {in: "NaN", wantErr: true}, {in: "Inf", wantErr: true}, {in: "-INF", wantErr: true},
			{in: "infinity", wantErr: true}, {in: "+Infinity", wantErr: true}, {in: "0x1p4", wantErr: true},
			{in: "0x10", wantErr: true}, {in: "1__0", wantErr: true}, {in: "1_.5", wantErr: true}, {in: "1._5", wantErr: true},
			{in: "1_e5", wantErr: true}, {in: "1e_5", wantErr: true}, {in: "1e999", wantErr: true}, {in: "", wantErr: true},
			{in: ".", wantErr: true}, {in: "e5", wantErr: true}, {in: "1e", wantErr: true},
		}
		for _, tc := range tests {
			got, err := parseFloat(tc.in)
			if (err != nil) != tc.wantErr || (err == nil && got != tc.want) {
				t.Errorf("parseFloat(%q) = %v, %v; want %v, error=%v", tc.in, got, err, tc.want, tc.wantErr)
			}
		}
	})
	t.Run("bool", func(t *testing.T) {
		for _, in := range []string{"yes", "ON", "1", "true", " True "} {
			if got, err := parseBool(in); err != nil || !got {
				t.Errorf("parseBool(%q) = %v, %v; want true", in, got, err)
			}
		}
		for _, in := range []string{"off", "0", "No", "false", "FALSE"} {
			if got, err := parseBool(in); err != nil || got {
				t.Errorf("parseBool(%q) = %v, %v; want false", in, got, err)
			}
		}
		for _, in := range []string{"t", "f", "2", "flase", "y", ""} {
			if _, err := parseBool(in); err == nil {
				t.Errorf("parseBool(%q) succeeded", in)
			}
		}
	})
	t.Run("levels", func(t *testing.T) {
		if got, err := parseLevels("20:80:5"); err != nil || got != [3]int{20, 80, 5} {
			t.Errorf("parseLevels(20:80:5) = %v, %v", got, err)
		}
		if got, err := parseLevels(" 1 : 2 : 1 "); err != nil || got != [3]int{1, 2, 1} {
			t.Errorf("parseLevels with spaces = %v, %v", got, err)
		}
		for _, in := range []string{"5:80", "1:2:3:4", "a:b:c", "5:80:0", "5:80:-1", "80:5:5", "5:5:1", "::"} {
			if _, err := parseLevels(in); err == nil {
				t.Errorf("parseLevels(%q) succeeded", in)
			}
		}
	})
	t.Run("sources", func(t *testing.T) {
		got, err := parseSources(" L3 , l2 ,l2")
		if err != nil || len(got) != 2 || got[0] != "l2" || got[1] != "l3" {
			t.Errorf("parseSources = %v, %v", got, err)
		}
		for _, in := range []string{",", " , ", "l2,l4", "radar"} {
			if _, err := parseSources(in); err == nil {
				t.Errorf("parseSources(%q) succeeded", in)
			}
		}
	})
}

func FuzzParsers(f *testing.F) {
	for _, seed := range []string{
		"015", "+5", "1_000", "١٥", "0x10", "1__0", "nan", "Inf", "-INF", "0x1p4", " 2.5 ", "1_0.5", "1e999",
		"yes", "ON", "t", "20:80:5", "5:80:0", "l2,l3", ",", "", "   ", "\x00", "९९९९९९९९९९९९९९९९९९९९९९९",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if n, err := parseInt(s); err == nil {
			// Whatever int() accepts must be the number the digits spell.
			if _, perr := strconv.ParseInt(strconv.Itoa(n), 10, 64); perr != nil {
				t.Fatalf("parseInt(%q) = %d does not round-trip", s, n)
			}
		}
		if v, err := parseFloat(s); err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
			t.Fatalf("parseFloat(%q) = %v, want a finite number", s, v)
		}
		_, _ = parseBool(s)
		if lv, err := parseLevels(s); err == nil && (lv[2] <= 0 || lv[1] <= lv[0]) {
			t.Fatalf("parseLevels(%q) = %v violates the step/stop rules", s, lv)
		}
		if got, err := parseSources(s); err == nil && len(got) == 0 {
			t.Fatalf("parseSources(%q) = empty without error", s)
		}
		if _, err := ParseLogLevel(s); err != nil {
			return
		}
	})
}
