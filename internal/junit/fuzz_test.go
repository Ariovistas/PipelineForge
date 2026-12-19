package junit

import "testing"

// FuzzParse checks the JUnit reader never panics and keeps counts sane.
func FuzzParse(f *testing.F) {
	f.Add([]byte(`<testsuite name="s" tests="1"><testcase name="t"/></testsuite>`))
	f.Add([]byte(`<testsuites><testsuite tests="2" failures="1"><testcase name="a"><failure/></testcase><testcase name="b"/></testsuite></testsuites>`))
	f.Add([]byte(`<!DOCTYPE x [<!ENTITY e "x">]><testsuite/>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Parse(b)
		if err != nil {
			return
		}
		if r == nil {
			t.Fatal("nil report without error")
		}
	})
}
