package logs

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzRedactLine checks that a known secret never survives redaction and
// that sanitized output is always valid UTF-8 without terminal escapes.
func FuzzRedactLine(f *testing.F) {
	f.Add("token=pf_fake_secret_value_000 done", "pf_fake_secret_value_000")
	f.Add("\x1b[31mred\x1b[0m", "zzzzzzzz")
	f.Fuzz(func(t *testing.T, line, secret string) {
		out := Sanitize(line)
		if !utf8.ValidString(out) || strings.ContainsRune(out, 0x1b) {
			t.Fatalf("sanitize left unsafe output %q", out)
		}
		if len(secret) < 8 || !utf8.ValidString(secret) || Sanitize(secret) != secret {
			return
		}
		if strings.Contains(RedactLine(line, []string{secret}), secret) {
			t.Fatalf("secret survived redaction")
		}
	})
}
