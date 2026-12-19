package yamlite

import (
	"reflect"
	"strings"
	"testing"
)

func TestParsePipelineShape(t *testing.T) {
	src := `# sample
version: 1
name: sample-ci
jobs:
  lint:
    image: "registry.local/pf/toolchain@sha256:abc"
    argv: ["go", "vet", "./..."]   # trailing comment
    timeout_seconds: 120
  test:
    needs: [lint]
    argv:
      - go
      - 'test'
    outputs: [{name: junit, path: out/junit.xml}]
    extra:
      - name: a
        path: out/a.txt
`
	v, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	if m["version"] != int64(1) || m["name"] != "sample-ci" {
		t.Fatalf("top: %#v", m)
	}
	jobs := m["jobs"].(map[string]any)
	lint := jobs["lint"].(map[string]any)
	if !reflect.DeepEqual(lint["argv"], []any{"go", "vet", "./..."}) {
		t.Fatalf("argv: %#v", lint["argv"])
	}
	test := jobs["test"].(map[string]any)
	if !reflect.DeepEqual(test["argv"], []any{"go", "test"}) {
		t.Fatalf("block argv: %#v", test["argv"])
	}
	outs := test["outputs"].([]any)
	if outs[0].(map[string]any)["path"] != "out/junit.xml" {
		t.Fatalf("outputs: %#v", outs)
	}
	extra := test["extra"].([]any)
	if extra[0].(map[string]any)["path"] != "out/a.txt" {
		t.Fatalf("extra: %#v", extra)
	}
}

func TestRejectsUnsafeOrAmbiguousSyntax(t *testing.T) {
	cases := map[string]string{
		"anchor":       "a: &x 1\n",
		"alias":        "a: 1\nb: *x\n",
		"tag":          "a: !!str 1\n",
		"merge":        "a:\n  <<: {b: 1}\n",
		"duplicate":    "a: 1\na: 2\n",
		"flowdup":      "a: {b: 1, b: 2}\n",
		"block scalar": "a: |\n  text\n",
		"tabs":         "a:\n\tb: 1\n",
		"multi doc":    "a: 1\n---\nb: 2\n",
		"open flow":    "a: [1, 2\n",
		"bad indent":   "a:\n    b: 1\n  c: 2\n",
		"unterminated": "a: \"abc\n",
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: expected an error", name)
		} else if !strings.HasPrefix(err.Error(), "line ") {
			t.Errorf("%s: error has no line number: %v", name, err)
		}
	}
}

func TestScalarTypes(t *testing.T) {
	v, err := Parse([]byte("a: 12\nb: 1.5\nc: true\nd: ~\ne: '12'\nf: \"x\\ty\"\ng: it''s\nh: 'it''s'\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	want := map[string]any{"a": int64(12), "b": 1.5, "c": true, "d": nil, "e": "12", "f": "x\ty", "g": "it''s", "h": "it's"}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %#v", m)
	}
}
