package scan

// Require is the wire contract of the require query parameter (design §4.1):
// the completeness a full-image scan must have. The zero value means no
// requirement. The pipeline and `radar frames` share it so both apply one rule.
type Require string

const (
	// RequireSweep asks for a sweep that spans 360 degrees.
	RequireSweep Require = "sweep"
	// RequireVolume asks for a complete volume.
	RequireVolume Require = "volume"
)

// ParseRequire matches s exactly (case-sensitive) against the two accepted
// values; anything else, including "", is not ok.
func ParseRequire(s string) (Require, bool) {
	switch r := Require(s); r {
	case RequireSweep, RequireVolume:
		return r, true
	}
	return "", false
}

// Passes reports whether a scan with the given completeness meets r. The zero
// value always passes; an unknown value fails closed so a bad rule never
// serves a partial image.
func (r Require) Passes(complete, spans360 bool) bool {
	switch r {
	case "":
		return true
	case RequireVolume:
		return complete
	case RequireSweep:
		return spans360
	}
	return false
}
