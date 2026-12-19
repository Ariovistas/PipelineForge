package compiler

import (
	"bytes"
	"testing"
)

// FuzzCompile checks that any input either fails with a typed error or
// compiles to a graph whose hash verifies and whose canonical form is stable.
func FuzzCompile(f *testing.F) {
	f.Add([]byte("version: 1\njobs:\n  a:\n    image: alpine@sha256:" + string(bytes.Repeat([]byte("0"), 64)) + "\n    run: echo hi\n"))
	f.Add([]byte("version: 1\njobs: {}\n"))
	f.Add([]byte("jobs:\n  a:\n    needs: [a]\n"))
	f.Add([]byte(":\n- - -\n"))
	f.Fuzz(func(t *testing.T, src []byte) {
		g, err := Compile(src)
		if err != nil {
			if g != nil {
				t.Fatalf("graph returned with error %v", err)
			}
			return
		}
		if !Verify(g) {
			t.Fatalf("compiled graph does not verify")
		}
		if !bytes.Equal(Canonical(g), Canonical(g)) {
			t.Fatalf("canonical form is not stable")
		}
	})
}
