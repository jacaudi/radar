package config

import (
	"fmt"
	"strings"
	"unicode"
)

// trim is Python's str.strip(): it removes Unicode whitespace, which includes
// the four ASCII separators U+001C..U+001F that strings.TrimSpace keeps.
func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
	})
}

// guardBlank is the one rule for the empty string, applied to every key:
// unset falls back to the default, set-but-blank is an error (config.py's
// blank()). A rendered-but-empty Helm value must not start the service.
func guardBlank(keys []string, get func(string) (string, bool)) error {
	for _, key := range keys {
		if raw, ok := get(key); ok && trim(raw) == "" {
			return fmt.Errorf("%s is set but empty; unset it to use the default", key)
		}
	}
	return nil
}
