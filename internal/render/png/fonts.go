package png

import (
	"embed"
	"fmt"
	"sync"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font"
)

// The DejaVu faces matplotlib draws with, embedded so the image does not
// depend on fonts installed where it runs. Their licence is in .github/licenses/NOTICE.
//
//go:embed fonts/DejaVuSans.ttf fonts/DejaVuSans-Bold.ttf
var fontFS embed.FS

// fontSet holds the parsed fonts. A *truetype.Font is immutable once parsed,
// so one set is shared by every render in the process.
type fontSet struct{ regular, bold *truetype.Font }

// loadFonts parses the embedded fonts on first use. sync.OnceValues caches the
// error too: the bytes are compiled in, so a failure cannot heal.
//
//nolint:gochecknoglobals // memoizes the immutable embedded fonts; a pure var expression (go-standards §5.4)
var loadFonts = sync.OnceValues(parseFonts)

func parseFonts() (*fontSet, error) {
	var set fontSet
	for _, f := range []struct {
		file string
		dst  **truetype.Font
	}{{"fonts/DejaVuSans.ttf", &set.regular}, {"fonts/DejaVuSans-Bold.ttf", &set.bold}} {
		raw, err := fontFS.ReadFile(f.file)
		if err != nil {
			return nil, err
		}
		if *f.dst, err = truetype.Parse(raw); err != nil {
			return nil, fmt.Errorf("png: parse %s: %w", f.file, err)
		}
	}
	return &set, nil
}

// newFace returns a face for f at pt points on a dpi-pixels-per-inch device.
// A font.Face is not safe for concurrent use (x/image/font), so a render
// creates its own and never shares it.
//
//nolint:ireturn // truetype.NewFace returns the interface; callers need font.Face
func newFace(f *truetype.Font, pt, dpi float64) font.Face {
	return truetype.NewFace(f, &truetype.Options{Size: pt, DPI: dpi, Hinting: font.HintingNone})
}

// measure is the advance width of s in pixels, kerning included.
func measure(face font.Face, s string) float64 {
	return float64(font.MeasureString(face, s)) / 64
}
