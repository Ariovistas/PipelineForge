package logs

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSplitTokenAcrossChunksIsRedacted(t *testing.T) {
	r := &Redactor{}
	var lines []string
	lines = append(lines, r.Write([]byte("start\nexport DEMO_API_TO"))...)
	lines = append(lines, r.Write([]byte("KEN=pf_synthetic_split_value_0000 done\n"))...)
	lines = append(lines, r.Flush()...)
	got := strings.Join(lines, "|")
	if strings.Contains(got, "pf_synthetic_split") || !strings.Contains(got, "DEMO_API_TOKEN=[REDACTED]") {
		t.Fatalf("token leaked or not masked: %q", got)
	}
}

func TestControlCharactersAndInvalidUTF8AreMadeSafe(t *testing.T) {
	got := Sanitize("\x1b[31mred\x1b[0m\tok \xff\xfe bell\a")
	if strings.ContainsRune(got, 0x1b) || strings.ContainsRune(got, 7) {
		t.Fatalf("control characters survived: %q", got)
	}
	if !strings.Contains(got, `\x1b[31mred`) || !strings.Contains(got, "\uFFFD") || !strings.Contains(got, "\t") {
		t.Fatalf("unexpected sanitize result: %q", got)
	}
}

func TestPEMBlockIsMaskedLineByLine(t *testing.T) {
	r := &Redactor{}
	// The PEM markers are built at run time so no key-shaped block sits in
	// the source; the body is base64 of "ABCDEFGHIJKLMNOP" and "fake-key-body".
	kind := "OPENSSH " + "PRIVATE KEY"
	in := "before\n-----BEGIN " + kind + "-----\nQUJDREVGR0hJSktMTU5PUA==\nZmFrZS1rZXktYm9keQ==\n-----END " + kind + "-----\nafter\n"
	lines := r.Write([]byte(in))
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "QUJDREVG") || strings.Contains(joined, "ZmFrZS1r") {
		t.Fatalf("key body leaked: %q", joined)
	}
	if lines[0] != "before" || lines[len(lines)-1] != "after" {
		t.Fatalf("surrounding lines changed: %q", lines)
	}
}

func TestKnownValuesAndHeadersAreMasked(t *testing.T) {
	got := RedactLine("Authorization: Basic ZmFrZTpmYWtl and value fixture-known-value-123", []string{"fixture-known-value-123"})
	if strings.Contains(got, "ZmFrZTpmYWtl") || strings.Contains(got, "fixture-known-value-123") {
		t.Fatalf("not masked: %q", got)
	}
	jwt := RedactLine("token eyJhbGciOiJub25lIn0.eyJzdWIiOiJkZW1vIn0.c2lnbmF0dXJlLWZha2U", nil)
	if strings.Contains(jwt, "eyJzdWIi") {
		t.Fatalf("jwt survived: %q", jwt)
	}
}

func TestLongLinesAreSplitNotBufferedForever(t *testing.T) {
	r := &Redactor{}
	lines := r.Write([]byte(strings.Repeat("a", MaxLineBytes*2+10)))
	if len(lines) != 2 || len(lines[0]) != MaxLineBytes {
		t.Fatalf("got %d lines", len(lines))
	}
	if rest := r.Flush(); len(rest) != 1 || len(rest[0]) != 10 {
		t.Fatalf("rest %v", rest)
	}
}

func newWriter(t *testing.T) (*Writer, string, string) {
	t.Helper()
	d := t.TempDir()
	jp, tp := filepath.Join(d, "a.jsonl"), filepath.Join(d, "a.log")
	w, err := Create(jp, tp, nil)
	if err != nil {
		t.Fatal(err)
	}
	return w, jp, tp
}

func TestReconnectWithCursorNeverDuplicates(t *testing.T) {
	w, jp, _ := newWriter(t)
	for i := 0; i < 10; i++ {
		w.Write([]byte("line\n"))
	}
	p1, err := Read(jp, 0, 4)
	if err != nil || len(p1.Records) != 4 || p1.Next != 4 || p1.Ended {
		t.Fatalf("page1 %+v %v", p1, err)
	}
	w.Write([]byte("tail"))
	w.Close()
	p2, _ := Read(jp, p1.Next, 100)
	if len(p2.Records) != 8 || p2.Records[0].Seq != 5 || !p2.Ended {
		t.Fatalf("page2 %+v", p2)
	}
	seen := map[int64]bool{}
	for _, r := range append(p1.Records, p2.Records...) {
		if seen[r.Seq] {
			t.Fatalf("duplicate seq %d", r.Seq)
		}
		seen[r.Seq] = true
	}
}

func TestExpiredRecordsReportAGap(t *testing.T) {
	d := t.TempDir()
	jp := filepath.Join(d, "a.jsonl")
	os.WriteFile(jp, []byte(`{"seq":7,"t":"x","text":"kept"}`+"\n"), 0o600)
	p, _ := Read(jp, 2, 10)
	if !p.Gap || len(p.Records) != 1 {
		t.Fatalf("expected a gap: %+v", p)
	}
}

func TestFloodIsCappedWithAMarker(t *testing.T) {
	w, jp, tp := newWriter(t)
	line := strings.Repeat("x", 1000) + "\n"
	for i := 0; i < 2000; i++ {
		w.Write([]byte(line))
	}
	w.Close()
	st, _ := os.Stat(tp)
	if st.Size() > MaxLogBytes+200 || !w.Truncated() {
		t.Fatalf("log size %d truncated=%v", st.Size(), w.Truncated())
	}
	p, _ := Read(jp, 0, 5000)
	var marked bool
	for _, r := range p.Records {
		if r.Mark == "truncated" {
			marked = true
		}
	}
	if !marked || !p.Ended {
		t.Fatal("no truncation marker or end record")
	}
}

func TestConcurrentWritesKeepMonotonicSequence(t *testing.T) {
	w, jp, _ := newWriter(t)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				w.Write([]byte("concurrent line\n"))
			}
		}()
	}
	wg.Wait()
	w.Close()
	p, _ := Read(jp, 0, 10000)
	for i, r := range p.Records {
		if r.Seq != int64(i+1) {
			t.Fatalf("record %d has seq %d", i, r.Seq)
		}
	}
	if len(p.Records) != 401 {
		t.Fatalf("got %d records", len(p.Records))
	}
}
