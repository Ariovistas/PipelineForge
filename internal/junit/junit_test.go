package junit

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const mixed = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="unit" tests="4">
    <testcase classname="a" name="ok_one" time="0.010"/>
    <testcase classname="a" name="ok_two" time="0.020"/>
    <testcase classname="a" name="broken" time="0.5"><failure message="expected 2, got 3">trace</failure></testcase>
    <testcase classname="a" name="later"><skipped/></testcase>
  </testsuite>
  <testsuite name="integration">
    <testcase name="db" time="1.25"><error message="connection refused"/></testcase>
  </testsuite>
</testsuites>`

func TestMixedReportCountsMatchIndependentTotals(t *testing.T) {
	r, err := Parse([]byte(mixed))
	if err != nil {
		t.Fatal(err)
	}
	want := Report{Suites: 2, Tests: 5, Failures: 1, Errors: 1, Skipped: 1, Seconds: 1.78}
	if r.Suites != want.Suites || r.Tests != want.Tests || r.Failures != want.Failures || r.Errors != want.Errors || r.Skipped != want.Skipped || r.Seconds != want.Seconds {
		t.Fatalf("got %+v", r)
	}
	if r.Passed() {
		t.Fatal("a report with failures must not pass")
	}
	if r.Cases[2].Message != "expected 2, got 3" || r.Cases[4].Status != "error" {
		t.Fatalf("cases: %+v", r.Cases)
	}
}

func TestBareSuiteRootFromTheFixture(t *testing.T) {
	r, err := Parse([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<testsuite name="fixture" tests="3" failures="0"><testcase classname="fixture" name="a"/><testcase classname="fixture" name="b"/><testcase classname="fixture" name="c"/></testsuite>`))
	if err != nil || r.Tests != 3 || !r.Passed() {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRejectsMalformedAndHostileReports(t *testing.T) {
	deep := strings.Repeat("<testsuite name=\"x\">", MaxDepth+1)
	cases := map[string]string{
		"empty":          "",
		"wrong root":     "<html></html>",
		"unclosed":       "<testsuite name=\"x\"><testcase name=\"a\">",
		"doctype":        `<?xml version="1.0"?><!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/passwd">]><testsuite name="x"><testcase name="&e;"/></testsuite>`,
		"declared lies":  `<testsuite name="x" tests="50"></testsuite>`,
		"negative count": `<testsuite name="x" tests="-1"></testsuite>`,
		"bad time":       `<testsuite name="x"><testcase name="a" time="NaN"/></testsuite>`,
		"nameless case":  `<testsuite name="x"><testcase/></testsuite>`,
		"too deep":       deep,
		"orphan case":    `<testsuites><testcase name="a"/></testsuites>`,
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
}

func TestZeroCasesParsesButDoesNotPass(t *testing.T) {
	r, err := Parse([]byte(`<testsuite name="empty" tests="0"></testsuite>`))
	if err != nil || r.Tests != 0 || r.Passed() {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestCaseLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<testsuite name="big">`)
	for i := 0; i <= MaxCases; i++ {
		fmt.Fprintf(&b, `<testcase name="c%d"/>`, i)
	}
	b.WriteString(`</testsuite>`)
	if _, err := Parse([]byte(b.String())); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected the case limit to apply, got %v", err)
	}
}
