// Package junit reads bounded JUnit XML reports into normalized counts.
//
// Go's encoding/xml never resolves external entities or fetches DTDs, so
// the classic XXE attacks do not apply. On top of that the reader caps the
// report size, element nesting, text length and number of test cases, and
// it cross-checks declared totals against the cases it actually saw: a
// report that claims 50 tests but lists none is rejected, not trusted.
package junit

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// Limits.
const (
	MaxBytes = 4 << 20
	MaxDepth = 32
	MaxCases = 20000
	MaxText  = 64 << 10
)

// Case is one test case.
type Case struct {
	Suite   string  `json:"suite"`
	Class   string  `json:"class,omitempty"`
	Name    string  `json:"name"`
	Status  string  `json:"status"` // passed | failed | error | skipped
	Seconds float64 `json:"seconds,omitempty"`
	Message string  `json:"message,omitempty"`
}

// Report is the normalized result.
type Report struct {
	Suites   int     `json:"suites"`
	Tests    int     `json:"tests"`
	Failures int     `json:"failures"`
	Errors   int     `json:"errors"`
	Skipped  int     `json:"skipped"`
	Seconds  float64 `json:"seconds"`
	Cases    []Case  `json:"cases"`
}

// Passed reports whether at least one test ran and none failed or errored.
func (r *Report) Passed() bool { return r.Tests > 0 && r.Failures == 0 && r.Errors == 0 }

// ErrInvalid wraps every rejection.
var ErrInvalid = errors.New("invalid JUnit report")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

type suiteDecl struct {
	name                       string
	tests, failures, errs, skp int
	hasTests                   bool
	seen                       int
}

// Parse reads a report. Both <testsuites> and a bare <testsuite> root work.
func Parse(b []byte) (*Report, error) {
	if len(b) > MaxBytes {
		return nil, bad("report is %d bytes; the limit is %d", len(b), MaxBytes)
	}
	if bytes.Contains(b, []byte("<!DOCTYPE")) || bytes.Contains(b, []byte("<!ENTITY")) {
		return nil, bad("document type declarations and entities are not accepted")
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = true
	rep := &Report{}
	var stack []string
	var suites []*suiteDecl
	var cur *Case
	root := ""
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, bad("%v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) >= MaxDepth {
				return nil, bad("elements are nested more than %d deep", MaxDepth)
			}
			name := t.Name.Local
			if len(stack) == 0 {
				root = name
				if name != "testsuites" && name != "testsuite" {
					return nil, bad("root element is <%s>, expected <testsuites> or <testsuite>", name)
				}
			}
			stack = append(stack, name)
			switch name {
			case "testsuite":
				sd := &suiteDecl{name: attr(t, "name")}
				for _, a := range []struct {
					k string
					p *int
				}{{"tests", &sd.tests}, {"failures", &sd.failures}, {"errors", &sd.errs}, {"skipped", &sd.skp}} {
					if v := attr(t, a.k); v != "" {
						n, err := strconv.Atoi(v)
						if err != nil || n < 0 {
							return nil, bad("suite %q has a bad %s count %q", sd.name, a.k, v)
						}
						*a.p = n
						if a.k == "tests" {
							sd.hasTests = true
						}
					}
				}
				suites = append(suites, sd)
				rep.Suites++
			case "testcase":
				if len(suites) == 0 {
					return nil, bad("a test case appears outside any suite")
				}
				if len(rep.Cases) >= MaxCases {
					return nil, bad("more than %d test cases", MaxCases)
				}
				secs := 0.0
				if v := attr(t, "time"); v != "" {
					f, err := strconv.ParseFloat(v, 64)
					if err != nil || f < 0 || math.IsInf(f, 0) || math.IsNaN(f) {
						return nil, bad("test case %q has a bad time %q", attr(t, "name"), v)
					}
					secs = f
				}
				cur = &Case{Suite: suites[len(suites)-1].name, Class: attr(t, "classname"), Name: attr(t, "name"), Status: "passed", Seconds: secs}
				if cur.Name == "" {
					return nil, bad("a test case has no name")
				}
			case "failure", "error", "skipped":
				if cur == nil {
					break
				}
				status := map[string]string{"failure": "failed", "error": "error", "skipped": "skipped"}[name]
				// The worst outcome wins: error > failed > skipped.
				rank := map[string]int{"passed": 0, "skipped": 1, "failed": 2, "error": 3}
				if rank[status] > rank[cur.Status] {
					cur.Status = status
					cur.Message = clip(attr(t, "message"), 300)
				}
			}
		case xml.CharData:
			if len(t) > MaxText {
				return nil, bad("a text node is longer than %d bytes", MaxText)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, bad("unbalanced elements")
			}
			name := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if name == "testcase" && cur != nil {
				rep.Cases = append(rep.Cases, *cur)
				rep.Seconds += cur.Seconds
				suites[len(suites)-1].seen++
				switch cur.Status {
				case "failed":
					rep.Failures++
				case "error":
					rep.Errors++
				case "skipped":
					rep.Skipped++
				}
				cur = nil
			}
		case xml.Directive:
			return nil, bad("directives are not accepted")
		}
	}
	if root == "" {
		return nil, bad("the report is empty")
	}
	if len(stack) != 0 {
		return nil, bad("the report ends inside <%s>", stack[len(stack)-1])
	}
	rep.Tests = len(rep.Cases)
	for _, s := range suites {
		if s.hasTests && s.tests != s.seen {
			return nil, bad("suite %q declares %d tests but lists %d", s.name, s.tests, s.seen)
		}
	}
	rep.Seconds = math.Round(rep.Seconds*1000) / 1000
	return rep, nil
}

func attr(t xml.StartElement, k string) string {
	for _, a := range t.Attr {
		if a.Name.Local == k {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
