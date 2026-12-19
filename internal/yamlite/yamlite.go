// Package yamlite parses the strict YAML subset that PipelineForge accepts
// for pipeline files.
//
// Supported: block mappings, block sequences, flow sequences and flow
// mappings that close on the same line, plain, single-quoted and
// double-quoted scalars, and comments.
//
// Rejected on purpose: anchors, aliases, tags, merge keys, duplicate keys,
// block scalars (| and >), multiple documents, directives and tab
// indentation. Values come back as map[string]any, []any, string, int64,
// float64, bool or nil.
package yamlite

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Error is a parse error with a 1-based line number.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

type line struct {
	no     int
	indent int
	text   string // content after indentation, comment stripped, right-trimmed
}

// MaxBytes bounds the input size.
const MaxBytes = 256 * 1024

// Parse parses one document.
func Parse(src []byte) (any, error) {
	if len(src) > MaxBytes {
		return nil, &Error{1, fmt.Sprintf("document is larger than %d bytes", MaxBytes)}
	}
	if !utf8.Valid(src) {
		return nil, &Error{1, "document is not valid UTF-8"}
	}
	text := strings.TrimPrefix(string(src), "\ufeff")
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var lines []line
	seenContent := false
	for i, r := range raw {
		no := i + 1
		ind := 0
		for ind < len(r) && (r[ind] == ' ' || r[ind] == '\t') {
			if r[ind] == '\t' {
				return nil, &Error{no, "tabs are not allowed in indentation"}
			}
			ind++
		}
		body, err := stripComment(r[ind:], no)
		if err != nil {
			return nil, err
		}
		body = strings.TrimRight(body, " \t")
		if body == "" {
			continue
		}
		if ind == 0 && (body == "---" || strings.HasPrefix(body, "--- ")) {
			if seenContent {
				return nil, &Error{no, "multiple documents are not supported"}
			}
			if strings.TrimSpace(body[3:]) != "" {
				return nil, &Error{no, "content after the document marker is not supported"}
			}
			continue
		}
		if ind == 0 && body == "..." {
			return nil, &Error{no, "document end markers are not supported"}
		}
		if ind == 0 && strings.HasPrefix(body, "%") {
			return nil, &Error{no, "directives are not supported"}
		}
		seenContent = true
		lines = append(lines, line{no: no, indent: ind, text: body})
	}
	if len(lines) == 0 {
		return nil, nil
	}
	p := &parser{lines: lines}
	v, next, err := p.block(0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if next < len(lines) {
		return nil, &Error{lines[next].no, "unexpected indentation"}
	}
	return v, nil
}

func stripComment(s string, no int) (string, error) {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inD:
			if c == '\\' {
				i++
			} else if c == '"' {
				inD = false
			}
		case inS:
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					inS = false
				}
			}
		case c == '"':
			inD = true
		case c == '\'':
			inS = true
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i], nil
		}
	}
	if inS || inD {
		return "", &Error{no, "unterminated quoted string"}
	}
	return s, nil
}

type parser struct {
	lines []line
}

func (p *parser) block(i, indent int) (any, int, error) {
	l := p.lines[i]
	if l.indent != indent {
		return nil, i, &Error{l.no, "unexpected indentation"}
	}
	if l.text == "-" || strings.HasPrefix(l.text, "- ") {
		return p.sequence(i, indent)
	}
	if _, _, ok := splitKey(l.text); ok {
		return p.mapping(i, indent)
	}
	// A lone scalar document.
	v, err := inline(l.text, l.no)
	return v, i + 1, err
}

func (p *parser) mapping(i, indent int) (any, int, error) {
	m := map[string]any{}
	for i < len(p.lines) {
		l := p.lines[i]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, i, &Error{l.no, "unexpected indentation"}
		}
		if l.text == "-" || strings.HasPrefix(l.text, "- ") {
			return nil, i, &Error{l.no, "sequence item where a mapping key was expected"}
		}
		kraw, rest, ok := splitKey(l.text)
		if !ok {
			return nil, i, &Error{l.no, "expected 'key: value'"}
		}
		key, err := keyString(kraw, l.no)
		if err != nil {
			return nil, i, err
		}
		if key == "<<" {
			return nil, i, &Error{l.no, "merge keys are not supported"}
		}
		if _, dup := m[key]; dup {
			return nil, i, &Error{l.no, fmt.Sprintf("duplicate key %q", key)}
		}
		if rest == "" {
			if i+1 < len(p.lines) && p.lines[i+1].indent > indent {
				v, next, err := p.block(i+1, p.lines[i+1].indent)
				if err != nil {
					return nil, i, err
				}
				m[key] = v
				i = next
				continue
			}
			// "key:" followed by a sequence at the same indent is common YAML.
			if i+1 < len(p.lines) && p.lines[i+1].indent == indent && (p.lines[i+1].text == "-" || strings.HasPrefix(p.lines[i+1].text, "- ")) {
				v, next, err := p.sequence(i+1, indent)
				if err != nil {
					return nil, i, err
				}
				m[key] = v
				i = next
				continue
			}
			m[key] = nil
			i++
			continue
		}
		v, err := inline(rest, l.no)
		if err != nil {
			return nil, i, err
		}
		m[key] = v
		i++
	}
	return m, i, nil
}

func (p *parser) sequence(i, indent int) (any, int, error) {
	out := []any{}
	for i < len(p.lines) {
		l := p.lines[i]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, i, &Error{l.no, "unexpected indentation"}
		}
		if !(l.text == "-" || strings.HasPrefix(l.text, "- ")) {
			break
		}
		rest := strings.TrimLeft(strings.TrimPrefix(l.text, "-"), " ")
		if rest == "" {
			if i+1 < len(p.lines) && p.lines[i+1].indent > indent {
				v, next, err := p.block(i+1, p.lines[i+1].indent)
				if err != nil {
					return nil, i, err
				}
				out = append(out, v)
				i = next
				continue
			}
			out = append(out, nil)
			i++
			continue
		}
		if _, _, ok := splitKey(rest); ok && !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, "[") {
			// "- key: value" starts a mapping whose indent is the column of key.
			col := indent + (len(l.text) - len(rest))
			saved := p.lines[i]
			p.lines[i] = line{no: l.no, indent: col, text: rest}
			v, next, err := p.mapping(i, col)
			p.lines[i] = saved
			if err != nil {
				return nil, i, err
			}
			out = append(out, v)
			i = next
			continue
		}
		v, err := inline(rest, l.no)
		if err != nil {
			return nil, i, err
		}
		out = append(out, v)
		i++
	}
	return out, i, nil
}

// splitKey finds "key: rest" or "key:" outside quotes and flow brackets.
func splitKey(s string) (string, string, bool) {
	if s == "" || s[0] == '[' || s[0] == '{' {
		return "", "", false
	}
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inD:
			if c == '\\' {
				i++
			} else if c == '"' {
				inD = false
			}
		case inS:
			if c == '\'' {
				inS = false
			}
		case c == '"' && i == 0:
			inD = true
		case c == '\'' && i == 0:
			inS = true
		case c == ':' && (i+1 == len(s) || s[i+1] == ' '):
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func keyString(raw string, no int) (string, error) {
	if raw == "" {
		return "", &Error{no, "empty key"}
	}
	if raw[0] == '"' || raw[0] == '\'' {
		v, n, err := quoted(raw, 0, no)
		if err != nil {
			return "", err
		}
		if n != len(raw) {
			return "", &Error{no, "unexpected text after quoted key"}
		}
		return v, nil
	}
	if strings.ContainsAny(raw[:1], "&*!|>%@`?[]{},") {
		return "", &Error{no, fmt.Sprintf("unsupported key syntax %q", raw)}
	}
	return raw, nil
}

func inline(s string, no int) (any, error) {
	switch s[0] {
	case '[', '{':
		f := &flow{s: s, no: no}
		v, err := f.value()
		if err != nil {
			return nil, err
		}
		f.space()
		if f.pos != len(s) {
			return nil, &Error{no, "unexpected text after flow collection (flow collections must close on the same line)"}
		}
		return v, nil
	case '"', '\'':
		v, n, err := quoted(s, 0, no)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s[n:]) != "" {
			return nil, &Error{no, "unexpected text after quoted string"}
		}
		return v, nil
	}
	return plain(s, no)
}

func quoted(s string, pos, no int) (string, int, error) {
	q := s[pos]
	var b strings.Builder
	i := pos + 1
	for i < len(s) {
		c := s[i]
		if q == '\'' {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i += 2
					continue
				}
				return b.String(), i + 1, nil
			}
			b.WriteByte(c)
			i++
			continue
		}
		if c == '"' {
			return b.String(), i + 1, nil
		}
		if c == '\\' {
			if i+1 >= len(s) {
				break
			}
			e := s[i+1]
			switch e {
			case '"', '\\', '/':
				b.WriteByte(e)
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'u':
				if i+6 > len(s) {
					return "", 0, &Error{no, "short \\u escape"}
				}
				r, err := strconv.ParseUint(s[i+2:i+6], 16, 32)
				if err != nil {
					return "", 0, &Error{no, "invalid \\u escape"}
				}
				b.WriteRune(rune(r))
				i += 6
				continue
			default:
				return "", 0, &Error{no, fmt.Sprintf("unsupported escape \\%c", e)}
			}
			i += 2
			continue
		}
		b.WriteByte(c)
		i++
	}
	return "", 0, &Error{no, "unterminated quoted string"}
}

var (
	intRe   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	floatRe = regexp.MustCompile(`^[-+]?([0-9]+\.[0-9]*|\.[0-9]+|[0-9]+(\.[0-9]*)?[eE][-+]?[0-9]+)$`)
)

func plain(s string, no int) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	switch s[0] {
	case '&':
		return nil, &Error{no, "anchors are not supported"}
	case '*':
		return nil, &Error{no, "aliases are not supported"}
	case '!':
		return nil, &Error{no, "tags are not supported"}
	case '|', '>':
		return nil, &Error{no, "block scalars are not supported"}
	case '%', '@', '`':
		return nil, &Error{no, fmt.Sprintf("a plain value cannot start with %q", s[0])}
	}
	switch s {
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	case "null", "Null", "NULL", "~":
		return nil, nil
	}
	if intRe.MatchString(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, &Error{no, fmt.Sprintf("integer %s is out of range", s)}
		}
		return n, nil
	}
	if floatRe.MatchString(s) {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsInf(f, 0) {
			return nil, &Error{no, fmt.Sprintf("number %s is out of range", s)}
		}
		return f, nil
	}
	return s, nil
}

type flow struct {
	s     string
	pos   int
	no    int
	depth int
}

func (f *flow) space() {
	for f.pos < len(f.s) && f.s[f.pos] == ' ' {
		f.pos++
	}
}

func (f *flow) value() (any, error) {
	f.space()
	if f.pos >= len(f.s) {
		return nil, &Error{f.no, "unexpected end of flow collection"}
	}
	switch f.s[f.pos] {
	case '[':
		return f.seq()
	case '{':
		return f.mapping()
	case '"', '\'':
		v, n, err := quoted(f.s, f.pos, f.no)
		if err != nil {
			return nil, err
		}
		f.pos = n
		return v, nil
	}
	start := f.pos
	for f.pos < len(f.s) && !strings.ContainsRune(",]}", rune(f.s[f.pos])) {
		f.pos++
	}
	return plain(f.s[start:f.pos], f.no)
}

func (f *flow) enter() error {
	f.depth++
	if f.depth > 8 {
		return &Error{f.no, "flow collections are nested too deeply"}
	}
	return nil
}

func (f *flow) seq() (any, error) {
	if err := f.enter(); err != nil {
		return nil, err
	}
	defer func() { f.depth-- }()
	f.pos++ // [
	out := []any{}
	f.space()
	if f.pos < len(f.s) && f.s[f.pos] == ']' {
		f.pos++
		return out, nil
	}
	for {
		v, err := f.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		f.space()
		if f.pos >= len(f.s) {
			return nil, &Error{f.no, "flow sequence must close on the same line"}
		}
		switch f.s[f.pos] {
		case ',':
			f.pos++
		case ']':
			f.pos++
			return out, nil
		default:
			return nil, &Error{f.no, "expected ',' or ']' in flow sequence"}
		}
	}
}

func (f *flow) mapping() (any, error) {
	if err := f.enter(); err != nil {
		return nil, err
	}
	defer func() { f.depth-- }()
	f.pos++ // {
	out := map[string]any{}
	f.space()
	if f.pos < len(f.s) && f.s[f.pos] == '}' {
		f.pos++
		return out, nil
	}
	for {
		f.space()
		var key string
		if f.pos < len(f.s) && (f.s[f.pos] == '"' || f.s[f.pos] == '\'') {
			k, n, err := quoted(f.s, f.pos, f.no)
			if err != nil {
				return nil, err
			}
			key, f.pos = k, n
			f.space()
			if f.pos >= len(f.s) || f.s[f.pos] != ':' {
				return nil, &Error{f.no, "expected ':' after key in flow mapping"}
			}
			f.pos++
		} else {
			start := f.pos
			for f.pos < len(f.s) && !(f.s[f.pos] == ':' && (f.pos+1 == len(f.s) || f.s[f.pos+1] == ' ')) {
				if strings.ContainsRune(",{}[]", rune(f.s[f.pos])) {
					return nil, &Error{f.no, "expected 'key: value' in flow mapping"}
				}
				f.pos++
			}
			if f.pos >= len(f.s) {
				return nil, &Error{f.no, "flow mapping must close on the same line"}
			}
			k, err := keyString(strings.TrimSpace(f.s[start:f.pos]), f.no)
			if err != nil {
				return nil, err
			}
			key = k
			f.pos++
		}
		if key == "<<" {
			return nil, &Error{f.no, "merge keys are not supported"}
		}
		if _, dup := out[key]; dup {
			return nil, &Error{f.no, fmt.Sprintf("duplicate key %q", key)}
		}
		v, err := f.value()
		if err != nil {
			return nil, err
		}
		out[key] = v
		f.space()
		if f.pos >= len(f.s) {
			return nil, &Error{f.no, "flow mapping must close on the same line"}
		}
		switch f.s[f.pos] {
		case ',':
			f.pos++
		case '}':
			f.pos++
			return out, nil
		default:
			return nil, &Error{f.no, "expected ',' or '}' in flow mapping"}
		}
	}
}
