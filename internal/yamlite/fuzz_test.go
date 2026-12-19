package yamlite

import "testing"

// FuzzParse checks the parser never panics or hangs on arbitrary input.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"a: 1\n", "a:\n  - b: [1, 2]\n", "\"x\": 'y'\n", "- - -\n", "a: |\n  text\n", "\t:\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, src []byte) { _, _ = Parse(src) })
}
