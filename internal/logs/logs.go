// Package logs turns raw job output into a safe, sequenced, bounded log.
//
// Job output is untrusted. Before anything is stored it is split into
// lines, decoded as UTF-8 (invalid bytes become U+FFFD), stripped of
// terminal control characters and passed through a redactor that keeps
// state across chunk boundaries, so a token split over two writes is still
// masked. Lines are stored as JSON records with a monotonic sequence so a
// viewer can reconnect with a cursor and never sees a line twice.
//
// Redaction reduces accidental exposure. It cannot promise to catch every
// secret in every encoding, and the plan says so too: no secrets are
// supplied to jobs in the first place.
package logs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits.
const (
	MaxLineBytes = 8 << 10 // longer lines are split, never buffered without bound
	MaxLogBytes  = 1 << 20 // stored bytes per attempt; the rest is dropped with a marker
)

// TruncationMarker is the text of the record written when the cap is hit.
const TruncationMarker = "[pipelineforge: log truncated at the size limit]"

var patterns = []struct {
	re  *regexp.Regexp
	rep string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----.*`), "[REDACTED PRIVATE KEY]"},
	{regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API_?KEY|ACCESS_?KEY)[A-Z0-9_]*)(\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`), "$1$2[REDACTED]"},
	{regexp.MustCompile(`(?i)\b(authorization|cookie|set-cookie|x-api-key)(\s*:\s*).+`), "$1$2[REDACTED]"},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "[REDACTED]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), "[REDACTED]"},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`), "[REDACTED]"},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`), "Bearer [REDACTED]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`), "[REDACTED JWT]"},
}

// Sanitize makes one line safe to show: valid UTF-8, no control characters
// other than tab. Escape sequences are shown as text, never interpreted.
func Sanitize(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r >= 0x80 && r < 0xa0: // C1 controls
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// RedactLine masks known secret shapes and configured values in one line.
func RedactLine(line string, known []string) string {
	for _, k := range known {
		if len(k) >= 6 {
			line = strings.ReplaceAll(line, k, "[REDACTED]")
		}
	}
	for _, p := range patterns {
		line = p.re.ReplaceAllString(line, p.rep)
	}
	return line
}

// Redactor is a stateful line splitter and redactor. Bytes that do not yet
// end a line are held back until the next write, so a secret that arrives
// in two pieces is seen whole. In a PEM block every line is masked until
// the END line.
type Redactor struct {
	Known   []string
	carry   []byte
	inPEM   bool
	Redacts int
}

// Write feeds raw bytes and returns the complete, safe lines.
func (r *Redactor) Write(p []byte) []string {
	r.carry = append(r.carry, p...)
	var out []string
	for {
		i := bytes.IndexByte(r.carry, '\n')
		if i < 0 {
			if len(r.carry) > MaxLineBytes {
				out = append(out, r.line(string(r.carry[:MaxLineBytes])))
				r.carry = append([]byte(nil), r.carry[MaxLineBytes:]...)
				continue
			}
			return out
		}
		if i > MaxLineBytes {
			i = MaxLineBytes
			out = append(out, r.line(string(r.carry[:i])))
			r.carry = append([]byte(nil), r.carry[i:]...)
			continue
		}
		out = append(out, r.line(strings.TrimSuffix(string(r.carry[:i]), "\r")))
		r.carry = append([]byte(nil), r.carry[i+1:]...)
	}
}

// Flush returns whatever is left as a final line.
func (r *Redactor) Flush() []string {
	if len(r.carry) == 0 {
		return nil
	}
	l := r.line(string(r.carry))
	r.carry = nil
	return []string{l}
}

func (r *Redactor) line(s string) string {
	if r.inPEM {
		if strings.Contains(s, "-----END ") && strings.Contains(s, "PRIVATE KEY-----") {
			r.inPEM = false
		}
		r.Redacts++
		return "[REDACTED PRIVATE KEY]"
	}
	if strings.Contains(s, "-----BEGIN ") && strings.Contains(s, "PRIVATE KEY-----") {
		r.inPEM = !strings.Contains(s, "-----END ")
	}
	clean := RedactLine(Sanitize(s), r.Known)
	if clean != Sanitize(s) {
		r.Redacts++
	}
	return clean
}

// Record is one stored log line.
type Record struct {
	Seq  int64  `json:"seq"`
	At   string `json:"t"`
	Text string `json:"text"`
	Mark string `json:"mark,omitempty"` // "truncated" or "end"
}

// Writer persists redacted records for one attempt, live, as JSON lines,
// and keeps a plain-text copy for evidence hashing.
type Writer struct {
	mu        sync.Mutex
	red       *Redactor
	jf, tf    *os.File
	jw, tw    *bufio.Writer
	seq       int64
	bytes     int
	truncated bool
	clock     func() time.Time
	closed    bool
}

// Create opens a writer. jsonPath gets records, textPath the plain log.
func Create(jsonPath, textPath string, known []string) (*Writer, error) {
	jf, err := os.OpenFile(jsonPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	tf, err := os.OpenFile(textPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		jf.Close()
		return nil, err
	}
	return &Writer{red: &Redactor{Known: known}, jf: jf, tf: tf, jw: bufio.NewWriter(jf), tw: bufio.NewWriter(tf), clock: time.Now}, nil
}

// Write implements io.Writer for the job's stdout and stderr.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return len(p), nil
	}
	for _, l := range w.red.Write(p) {
		w.emit(l, "")
	}
	w.flushLocked()
	return len(p), nil
}

func (w *Writer) emit(text, mark string) {
	if w.truncated && mark == "" {
		return
	}
	if mark == "" && w.bytes+len(text)+1 > MaxLogBytes {
		w.truncated = true
		text, mark = TruncationMarker, "truncated"
	}
	w.seq++
	b, _ := json.Marshal(Record{Seq: w.seq, At: w.clock().UTC().Format(time.RFC3339Nano), Text: text, Mark: mark})
	w.jw.Write(append(b, '\n'))
	if mark != "end" {
		w.tw.WriteString(text + "\n")
		w.bytes += len(text) + 1
	}
}

func (w *Writer) flushLocked() {
	w.jw.Flush()
	w.tw.Flush()
}

// Close flushes the last partial line and writes an end marker.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	for _, l := range w.red.Flush() {
		w.emit(l, "")
	}
	w.emit("", "end")
	w.flushLocked()
	w.closed = true
	e1 := w.jf.Sync()
	w.jf.Close()
	e2 := w.tf.Sync()
	w.tf.Close()
	return errors.Join(e1, e2)
}

// Truncated reports whether the cap was hit.
func (w *Writer) Truncated() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.truncated }

// Redactions reports how many lines were changed by redaction.
func (w *Writer) Redactions() int { w.mu.Lock(); defer w.mu.Unlock(); return w.red.Redacts }

// Page is a slice of records after a cursor.
type Page struct {
	Records []Record `json:"records"`
	Next    int64    `json:"next"`          // cursor for the next read
	Gap     bool     `json:"gap,omitempty"` // records after the cursor were no longer retained
	Ended   bool     `json:"ended"`
}

// Read returns up to max records with Seq > after.
func Read(jsonPath string, after int64, max int) (*Page, error) {
	f, err := os.Open(jsonPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	pg := &Page{Next: after}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	first := int64(-1)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue // a half-written last line; it will be complete next time
		}
		if first < 0 {
			first = r.Seq
		}
		if r.Mark == "end" {
			pg.Ended = true
		}
		if r.Seq <= after {
			continue
		}
		if len(pg.Records) >= max {
			pg.Ended = false
			break
		}
		pg.Records = append(pg.Records, r)
		pg.Next = r.Seq
	}
	if first > after+1 {
		pg.Gap = true
	}
	sort.Slice(pg.Records, func(a, b int) bool { return pg.Records[a].Seq < pg.Records[b].Seq })
	return pg, sc.Err()
}
