package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jacaudi/radar/internal/scan"
)

// decimalDigit maps any Unicode decimal digit to its ASCII counterpart, as
// Python's int() and float() read them: the digit's value is its offset from
// the start of the Nd range that contains it, modulo 10.
func decimalDigit(r rune) (rune, bool) {
	if r < unicode.MaxASCII {
		return r, r >= '0' && r <= '9'
	}
	if !unicode.Is(unicode.Nd, r) {
		return 0, false
	}
	// The digit's value is its offset from the start of its run of decimal
	// digits, modulo 10 (the run starts at a zero).
	zero := r
	for unicode.Is(unicode.Nd, zero-1) {
		zero--
	}
	return '0' + (r-zero)%10, true
}

// normalizeNumber trims the text, maps Unicode decimal digits to ASCII and
// removes the underscores Python allows, which sit between two digits and
// nowhere else. Anything else survives untouched for the caller's grammar to
// reject.
func normalizeNumber(raw string) (string, bool) {
	runes := []rune(trim(raw))
	out := make([]rune, 0, len(runes))
	for i, r := range runes {
		if d, ok := decimalDigit(r); ok {
			out = append(out, d)
			continue
		}
		if r != '_' {
			out = append(out, r)
			continue
		}
		before, after := false, false
		if i > 0 {
			_, before = decimalDigit(runes[i-1])
		}
		if i+1 < len(runes) {
			_, after = decimalDigit(runes[i+1])
		}
		if !before || !after {
			return "", false
		}
	}
	return string(out), true
}

// parseInt reads a base-10 integer by Python int()'s rules.
func parseInt(raw string) (int, error) {
	s, ok := normalizeNumber(raw)
	if !ok || !isIntegerText(s) {
		return 0, fmt.Errorf("must be an integer, got %q", raw)
	}
	n, err := strconv.ParseInt(s, 10, 0)
	if err != nil {
		return 0, fmt.Errorf("must be an integer, got %q", raw)
	}
	return int(n), nil
}

// isIntegerText reports whether s is an optional sign and then ASCII digits.
func isIntegerText(s string) bool {
	return digitsOnly(unsigned(s))
}

// unsigned drops one leading sign.
func unsigned(s string) string {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		return s[1:]
	}
	return s
}

func digitsOnly(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// parseFloat reads a finite decimal by Python float()'s rules. It rejects
// nan, inf and infinity in any case (config.py:172-175) and hex floats, which
// Go's ParseFloat accepts and Python's float() does not.
func parseFloat(raw string) (float64, error) {
	s, ok := normalizeNumber(raw)
	if !ok {
		return 0, fmt.Errorf("must be a number, got %q", raw)
	}
	switch strings.ToLower(unsigned(s)) {
	case "nan", "inf", "infinity":
		return 0, fmt.Errorf("must be finite, got %q", raw)
	}
	if !isDecimalText(s) {
		return 0, fmt.Errorf("must be a number, got %q", raw)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, fmt.Errorf("must be finite, got %q", raw)
	}
	return v, nil
}

// isDecimalText matches [+-] (digits [. [digits]] | . digits) [(e|E) [+-] digits].
func isDecimalText(s string) bool {
	mantissa, exponent, hasExp := strings.Cut(strings.ToLower(unsigned(s)), "e")
	if hasExp {
		if !digitsOnly(unsigned(exponent)) {
			return false
		}
	}
	whole, frac, hasPoint := strings.Cut(mantissa, ".")
	if !hasPoint {
		return digitsOnly(whole)
	}
	if whole == "" && frac == "" {
		return false
	}
	return (whole == "" || digitsOnly(whole)) && (frac == "" || digitsOnly(frac))
}

// parseBool reads 1/true/yes/on and 0/false/no/off, any case (config.py:185-201).
// Anything else is an error rather than a silent false: RENDER_SHOW_ROADS=flase
// must not read as off.
func parseBool(raw string) (bool, error) {
	switch strings.ToLower(trim(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("must be one of [0 1 false no off on true yes], got %q", raw)
}

// parseLevels reads start:stop:step (config.py:204-221). stop is exclusive.
func parseLevels(raw string) ([3]int, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return [3]int{}, fmt.Errorf("must be start:stop:step, got %q", raw)
	}
	var levels [3]int
	for i, p := range parts {
		n, err := parseInt(p)
		if err != nil {
			return [3]int{}, fmt.Errorf("components must be integers, got %q", raw)
		}
		levels[i] = n
	}
	if levels[2] <= 0 {
		return [3]int{}, fmt.Errorf("step must be > 0, got %d", levels[2])
	}
	if levels[1] <= levels[0] {
		return [3]int{}, fmt.Errorf("stop must be > start, got %q", raw)
	}
	return levels, nil
}

var errNoSource = errors.New("must name at least one source")

// parseSources reads a comma-separated source list such as "l2,l3"
// (config.py:224-240), returned sorted and without duplicates. An empty
// selection is an error: an empty required set would let /ready report ready
// with every bucket unreachable.
func parseSources(raw string) ([]string, error) {
	var names []string
	var unknown []string
	for part := range strings.SplitSeq(raw, ",") {
		name := strings.ToLower(trim(part))
		switch name {
		case "":
		case scan.SourceL2, scan.SourceL3:
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		default:
			if !slices.Contains(unknown, name) {
				unknown = append(unknown, name)
			}
		}
	}
	if len(names) == 0 && len(unknown) == 0 {
		return nil, fmt.Errorf("%w, got %q", errNoSource, raw)
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("has unknown source(s) %v, valid: [l2 l3]", unknown)
	}
	slices.Sort(names)
	return names, nil
}
