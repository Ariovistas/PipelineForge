package compiler

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

const img = "registry.local/pf/toolchain@sha256:0e3b9a1c6f4d2e8a7b5c3d1e9f0a2b4c6d8e0f1a3b5c7d9e1f2a4b6c8d0e2f4a"

func sample(order []string) string {
	jobs := map[string]string{
		"lint":    "    image: " + img + "\n    argv: [\"sh\", \"lint.sh\"]\n    timeout_seconds: 60\n",
		"test":    "    needs: [lint]\n    image: " + img + "\n    argv: [\"sh\", \"test.sh\"]\n    outputs: [{name: junit, path: out/junit.xml}]\n",
		"package": "    needs: [test, lint]\n    image: " + img + "\n    argv: [\"sh\", \"package.sh\"]\n    outputs: [{path: out/index.html, name: site}]\n",
	}
	var b strings.Builder
	b.WriteString("version: 1\nname: sample-ci\njobs:\n")
	for _, id := range order {
		b.WriteString("  " + id + ":\n" + jobs[id])
	}
	return b.String()
}

func TestCompileSample(t *testing.T) {
	g, err := Compile([]byte(sample([]string{"lint", "test", "package"})))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.Order, ",") != "lint,test,package" {
		t.Fatalf("order %v", g.Order)
	}
	if g.Jobs[2].Level != 2 || g.Jobs[0].TimeoutSeconds != 60 || g.Jobs[1].TimeoutSeconds != DefaultTimeout {
		t.Fatalf("normalization: %+v", g.Jobs)
	}
	if !Verify(g) {
		t.Fatal("hash does not verify")
	}
}

func TestHashIsStableUnderShuffledInput(t *testing.T) {
	a, err := Compile([]byte(sample([]string{"lint", "test", "package"})))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Compile([]byte(sample([]string{"package", "lint", "test"})))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash != b.Hash {
		t.Fatalf("hash changed with input order: %s vs %s", a.Hash, b.Hash)
	}
	c, _ := Compile([]byte(strings.Replace(sample([]string{"lint", "test", "package"}), "lint.sh", "lint2.sh", 1)))
	if c.Hash == a.Hash {
		t.Fatal("a changed argv must change the hash")
	}
}

func codes(err error) []string {
	var ce *Error
	if !errors.As(err, &ce) {
		return nil
	}
	var out []string
	for _, is := range ce.Issues {
		out = append(out, is.Code)
	}
	return out
}

func has(err error, code string) bool {
	for _, c := range codes(err) {
		if c == code {
			return true
		}
	}
	return false
}

func TestRejections(t *testing.T) {
	base := "version: 1\nname: x\njobs:\n"
	cases := map[string]struct{ src, code string }{
		"cycle":       {base + "  a:\n    needs: [b]\n    image: " + img + "\n    argv: [x]\n  b:\n    needs: [a]\n    image: " + img + "\n    argv: [x]\n", "cycle"},
		"missing":     {base + "  a:\n    needs: [ghost]\n    image: " + img + "\n    argv: [x]\n", "missing_dependency"},
		"self":        {base + "  a:\n    needs: [a]\n    image: " + img + "\n    argv: [x]\n", "self_dependency"},
		"unpinned":    {base + "  a:\n    image: registry.local/pf/toolchain:latest\n    argv: [x]\n", "unpinned_image"},
		"traversal":   {base + "  a:\n    image: " + img + "\n    argv: [x]\n    outputs: [{name: k, path: ../../etc/passwd}]\n", "unsafe_path"},
		"outside out": {base + "  a:\n    image: " + img + "\n    argv: [x]\n    outputs: [{name: k, path: src/main.go}]\n", "unsafe_path"},
		"absolute":    {base + "  a:\n    image: " + img + "\n    argv: [x]\n    outputs: [{name: k, path: /etc/passwd}]\n", "unsafe_path"},
		"privileged":  {base + "  a:\n    image: " + img + "\n    argv: [x]\n    privileged: true\n", "unsupported_option"},
		"unknown":     {base + "  a:\n    image: " + img + "\n    argv: [x]\n    colour: blue\n", "unknown_field"},
		"float":       {base + "  a:\n    image: " + img + "\n    argv: [x]\n    timeout_seconds: 1.5\n", "type"},
		"too long":    {base + "  a:\n    image: " + img + "\n    argv: [x]\n    timeout_seconds: 99999\n", "quota"},
		"interp":      {base + "  a:\n    image: " + img + "\n    argv: [sh, \"${{ secrets.TOKEN }}\"]\n", "interpolation"},
		"bad id":      {base + "  Build_All:\n    image: " + img + "\n    argv: [x]\n", "invalid_job_id"},
		"version":     {"version: 2\nname: x\njobs:\n  a:\n    image: " + img + "\n    argv: [x]\n", "unsupported_version"},
		"syntax":      {"version: 1\nname: x\njobs: &j\n", "syntax"},
	}
	for name, tc := range cases {
		_, err := Compile([]byte(tc.src))
		if !has(err, tc.code) {
			t.Errorf("%s: want %s, got %v", name, tc.code, err)
		}
	}
}

func TestCycleWitness(t *testing.T) {
	src := "version: 1\nname: x\njobs:\n"
	for _, j := range [][2]string{{"a", "c"}, {"b", "a"}, {"c", "b"}, {"d", ""}} {
		src += "  " + j[0] + ":\n    image: " + img + "\n    argv: [x]\n"
		if j[1] != "" {
			src += "    needs: [" + j[1] + "]\n"
		}
	}
	_, err := Compile([]byte(src))
	if err == nil || !strings.Contains(err.Error(), "a -> b -> c -> a") {
		t.Fatalf("want witness a -> b -> c -> a, got %v", err)
	}
}

// oracle computes the lexicographically smallest topological order by a
// different, quadratic method.
func oracle(deps map[string][]string) []string {
	done := map[string]bool{}
	var out []string
	for len(out) < len(deps) {
		var ready []string
		for id, ns := range deps {
			if done[id] {
				continue
			}
			ok := true
			for _, n := range ns {
				if !done[n] {
					ok = false
				}
			}
			if ok {
				ready = append(ready, id)
			}
		}
		sort.Strings(ready)
		done[ready[0]] = true
		out = append(out, ready[0])
	}
	return out
}

func TestRandomDAGsMatchOracle(t *testing.T) {
	r := rand.New(rand.NewSource(59))
	for round := 0; round < 200; round++ {
		n := 1 + r.Intn(30)
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("j%02d", r.Intn(1000)*100+i)
		}
		deps := map[string][]string{}
		for i, id := range ids {
			deps[id] = nil
			for k := 0; k < i; k++ {
				if r.Intn(4) == 0 {
					deps[id] = append(deps[id], ids[k])
				}
			}
		}
		perm := r.Perm(n)
		var b strings.Builder
		b.WriteString("version: 1\nname: rnd\njobs:\n")
		for _, p := range perm {
			id := ids[p]
			b.WriteString("  " + id + ":\n    image: " + img + "\n    argv: [x]\n")
			if len(deps[id]) > 0 {
				b.WriteString("    needs: [" + strings.Join(deps[id], ", ") + "]\n")
			}
		}
		g, err := Compile([]byte(b.String()))
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		want := oracle(deps)
		if strings.Join(g.Order, ",") != strings.Join(want, ",") {
			t.Fatalf("round %d: order %v, oracle %v", round, g.Order, want)
		}
	}
}
