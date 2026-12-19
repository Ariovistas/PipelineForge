// Package compiler turns a pipeline file into a validated, deterministic
// execution graph (DAG) with a stable graph hash.
package compiler

import (
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"pipelineforge/internal/yamlite"
)

// Version is part of every graph hash: a new compiler version is a new graph.
const Version = "pipelineforge-compiler/0.2.0"

// Limits from the plan's local profile.
const (
	MaxJobs           = 100
	MaxEdges          = 500
	MaxNeeds          = 32
	MaxArgv           = 64
	MaxArgLen         = 4096
	MaxOutputs        = 10
	DefaultTimeout    = 300
	MaxTimeoutSeconds = 1800
)

var (
	slugRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	imageRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?(/[a-z0-9]([a-z0-9._-]*[a-z0-9])?)+@sha256:[0-9a-f]{64}$`)
	interpRe = regexp.MustCompile(`\$\{|\$\(|\{\{`)
)

// Output is one declared output file of a job.
type Output struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Job is a normalized job in the compiled graph.
type Job struct {
	ID             string   `json:"id"`
	Image          string   `json:"image"`
	Argv           []string `json:"argv"`
	Needs          []string `json:"needs"`
	Outputs        []Output `json:"outputs"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	Resources      string   `json:"resources"`
	Cache          bool     `json:"cache,omitempty"`
	Level          int      `json:"level"`
	SpecHash       string   `json:"spec_hash"`
}

// Graph is the compiled, normalized pipeline.
type Graph struct {
	Compiler string   `json:"compiler"`
	Version  int      `json:"version"`
	Name     string   `json:"name"`
	Order    []string `json:"order"`
	Jobs     []Job    `json:"jobs"` // in execution order
	Hash     string   `json:"graph_hash"`
}

// Issue is one validation problem, reported with a field path.
type Issue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error collects every issue found; nothing is enqueued when it is returned.
type Error struct{ Issues []Issue }

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "pipeline rejected (%d issue(s))", len(e.Issues))
	for _, is := range e.Issues {
		fmt.Fprintf(&b, "\n  %s [%s] %s", is.Path, is.Code, is.Message)
	}
	return b.String()
}

type checker struct{ issues []Issue }

func (c *checker) add(p, code, format string, a ...any) {
	c.issues = append(c.issues, Issue{Path: p, Code: code, Message: fmt.Sprintf(format, a...)})
}

// Compile parses and compiles pipeline source.
func Compile(src []byte) (*Graph, error) {
	doc, err := yamlite.Parse(src)
	if err != nil {
		return nil, &Error{Issues: []Issue{{Path: "$", Code: "syntax", Message: err.Error()}}}
	}
	return CompileValue(doc)
}

// CompileValue compiles an already parsed document.
func CompileValue(doc any) (*Graph, error) {
	c := &checker{}
	top, ok := doc.(map[string]any)
	if !ok {
		return nil, &Error{Issues: []Issue{{"$", "type", "the pipeline must be a mapping"}}}
	}
	known(c, "$", top, "version", "name", "jobs")
	g := &Graph{Compiler: Version}
	if v, ok := intField(c, "version", top["version"], true); ok {
		if v != 1 {
			c.add("version", "unsupported_version", "only version 1 is supported")
		}
		g.Version = v
	}
	if s, ok := top["name"].(string); ok && slugRe.MatchString(s) {
		g.Name = s
	} else {
		c.add("name", "invalid_name", "name must be a lowercase slug (a-z, 0-9, -; up to 40 characters)")
	}
	jobsRaw, ok := top["jobs"].(map[string]any)
	if !ok || len(jobsRaw) == 0 {
		c.add("jobs", "no_jobs", "jobs must be a non-empty mapping")
		return nil, &Error{Issues: c.issues}
	}
	if len(jobsRaw) > MaxJobs {
		c.add("jobs", "quota", "at most %d jobs are allowed, found %d", MaxJobs, len(jobsRaw))
	}
	ids := make([]string, 0, len(jobsRaw))
	for id := range jobsRaw {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	jobs := map[string]*Job{}
	for _, id := range ids {
		p := "jobs." + id
		if !slugRe.MatchString(id) {
			c.add(p, "invalid_job_id", "job IDs must be lowercase slugs (a-z, 0-9, -; up to 40 characters)")
			continue
		}
		jm, ok := jobsRaw[id].(map[string]any)
		if !ok {
			c.add(p, "type", "a job must be a mapping")
			continue
		}
		jobs[id] = job(c, p, id, jm)
	}
	// References.
	for _, id := range ids {
		j := jobs[id]
		if j == nil {
			continue
		}
		for _, n := range j.Needs {
			if n == id {
				c.add("jobs."+id+".needs", "self_dependency", "a job cannot need itself")
			} else if _, ok := jobsRaw[n]; !ok {
				c.add("jobs."+id+".needs", "missing_dependency", "needs %q, which is not a job in this pipeline", n)
			}
		}
	}
	edges := 0
	for _, j := range jobs {
		if j != nil {
			edges += len(j.Needs)
		}
	}
	if edges > MaxEdges {
		c.add("jobs", "quota", "at most %d dependency edges are allowed, found %d", MaxEdges, edges)
	}
	if len(c.issues) > 0 {
		return nil, &Error{Issues: c.issues}
	}
	order, cycle := topo(jobs)
	if cycle != nil {
		c.add("jobs", "cycle", "dependency cycle: %s", strings.Join(cycle, " -> "))
		return nil, &Error{Issues: c.issues}
	}
	g.Order = order
	for _, id := range order {
		j := jobs[id]
		for _, n := range j.Needs {
			if jobs[n].Level+1 > j.Level {
				j.Level = jobs[n].Level + 1
			}
		}
		j.SpecHash = hashJSON(struct {
			Compiler string
			Job      Job
		}{Version, Job{ID: j.ID, Image: j.Image, Argv: j.Argv, Needs: j.Needs, Outputs: j.Outputs, TimeoutSeconds: j.TimeoutSeconds, Resources: j.Resources, Cache: j.Cache}})
		g.Jobs = append(g.Jobs, *j)
	}
	g.Hash = graphHash(g)
	return g, nil
}

func graphHash(g *Graph) string {
	cp := *g
	cp.Hash = ""
	return hashJSON(cp)
}

// Verify recomputes a graph's hash.
func Verify(g *Graph) bool { return g.Hash != "" && graphHash(g) == g.Hash }

func hashJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	h := sha256.Sum256(append([]byte(Version+"\n"), b...))
	return "sha256:" + hex.EncodeToString(h[:])
}

func known(c *checker, p string, m map[string]any, allowed ...string) {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if ok[k] {
			continue
		}
		switch k {
		case "privileged", "volumes", "mounts", "secrets", "env", "environment", "network", "host_network", "services", "uses", "run", "shell":
			c.add(p+"."+k, "unsupported_option", "%q is not allowed in v1 pipelines (no secrets, host mounts, shells or privileged options)", k)
		default:
			c.add(p+"."+k, "unknown_field", "unknown field %q", k)
		}
	}
}

func intField(c *checker, p string, v any, required bool) (int, bool) {
	switch n := v.(type) {
	case nil:
		if required {
			c.add(p, "required", "%s is required", p)
		}
		return 0, false
	case int64:
		return int(n), true
	case float64:
		c.add(p, "type", "%s must be a whole number, not %v", p, n)
	default:
		c.add(p, "type", "%s must be a whole number", p)
	}
	return 0, false
}

func job(c *checker, p, id string, m map[string]any) *Job {
	known(c, p, m, "image", "argv", "needs", "outputs", "timeout_seconds", "resources", "cache")
	j := &Job{ID: id, Needs: []string{}, Outputs: []Output{}, TimeoutSeconds: DefaultTimeout, Resources: "small"}
	img, _ := m["image"].(string)
	switch {
	case img == "":
		c.add(p+".image", "required", "image is required and must be pinned by digest")
	case !strings.Contains(img, "@sha256:"):
		c.add(p+".image", "unpinned_image", "image %q is not pinned by digest (use name@sha256:<64 hex>); tags are display-only", img)
	case !imageRe.MatchString(img):
		c.add(p+".image", "invalid_image", "image %q is not a valid digest-pinned reference", img)
	default:
		j.Image = img
	}
	argv, ok := m["argv"].([]any)
	if !ok || len(argv) == 0 {
		c.add(p+".argv", "required", "argv must be a non-empty list of strings")
	} else if len(argv) > MaxArgv {
		c.add(p+".argv", "quota", "argv has %d entries; at most %d are allowed", len(argv), MaxArgv)
	} else {
		for i, a := range argv {
			s, ok := a.(string)
			ap := fmt.Sprintf("%s.argv[%d]", p, i)
			switch {
			case !ok:
				c.add(ap, "type", "argv entries must be strings (quote numbers)")
			case s == "" || len(s) > MaxArgLen || strings.ContainsRune(s, 0):
				c.add(ap, "invalid_arg", "argv entries must be 1-%d bytes with no NUL", MaxArgLen)
			case interpRe.MatchString(s):
				c.add(ap, "interpolation", "argv entry %q looks like interpolation; v1 pipelines pass arguments literally", s)
			default:
				j.Argv = append(j.Argv, s)
			}
		}
	}
	if v, ok := m["needs"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			c.add(p+".needs", "type", "needs must be a list of job IDs")
		} else {
			if len(list) > MaxNeeds {
				c.add(p+".needs", "quota", "at most %d needs are allowed", MaxNeeds)
			}
			seen := map[string]bool{}
			for _, n := range list {
				s, ok := n.(string)
				if !ok {
					c.add(p+".needs", "type", "needs entries must be job IDs")
					continue
				}
				if seen[s] {
					c.add(p+".needs", "duplicate", "%q is listed twice", s)
					continue
				}
				seen[s] = true
				j.Needs = append(j.Needs, s)
			}
			sort.Strings(j.Needs)
		}
	}
	if v, ok := m["outputs"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			c.add(p+".outputs", "type", "outputs must be a list of {name, path}")
		} else {
			if len(list) > MaxOutputs {
				c.add(p+".outputs", "quota", "at most %d outputs are allowed", MaxOutputs)
			}
			names := map[string]bool{}
			for i, o := range list {
				op := fmt.Sprintf("%s.outputs[%d]", p, i)
				om, ok := o.(map[string]any)
				if !ok {
					c.add(op, "type", "an output must be {name, path}")
					continue
				}
				known(c, op, om, "name", "path")
				name, _ := om["name"].(string)
				pth, _ := om["path"].(string)
				if !slugRe.MatchString(name) {
					c.add(op+".name", "invalid_name", "output names must be lowercase slugs")
					continue
				}
				if names[name] {
					c.add(op+".name", "duplicate", "output %q is declared twice", name)
					continue
				}
				names[name] = true
				if msg := checkOutputPath(pth); msg != "" {
					c.add(op+".path", "unsafe_path", "%s", msg)
					continue
				}
				j.Outputs = append(j.Outputs, Output{Name: name, Path: pth})
			}
			sort.Slice(j.Outputs, func(a, b int) bool { return j.Outputs[a].Name < j.Outputs[b].Name })
		}
	}
	if v, ok := m["timeout_seconds"]; ok {
		if n, ok := intField(c, p+".timeout_seconds", v, true); ok {
			if n < 1 || n > MaxTimeoutSeconds {
				c.add(p+".timeout_seconds", "quota", "timeout_seconds must be between 1 and %d", MaxTimeoutSeconds)
			} else {
				j.TimeoutSeconds = n
			}
		}
	}
	if v, ok := m["resources"]; ok {
		r, _ := v.(string)
		switch r {
		case "small", "medium", "large":
			j.Resources = r
		default:
			c.add(p+".resources", "invalid_resources", "resources must be small, medium or large")
		}
	}
	if v, ok := m["cache"]; ok {
		b, isBool := v.(bool)
		switch {
		case !isBool:
			c.add(p+".cache", "type", "cache must be true or false")
		case b && len(j.Outputs) == 0:
			c.add(p+".cache", "cache_not_allowed", "only jobs that declare outputs can be cached")
		case b && hasOutput(j, "junit"):
			c.add(p+".cache", "cache_not_allowed", "a job that produces a test report cannot be cached: a cache hit must never stand in for tests")
		default:
			j.Cache = b
		}
	}
	return j
}

func hasOutput(j *Job, name string) bool {
	for _, o := range j.Outputs {
		if o.Name == name {
			return true
		}
	}
	return false
}

// checkOutputPath allows only clean relative paths under out/.
func checkOutputPath(p string) string {
	switch {
	case p == "":
		return "path is required"
	case len(p) > 200:
		return "path is too long"
	case strings.Contains(p, "\\") || strings.ContainsRune(p, 0):
		return fmt.Sprintf("path %q uses a backslash or NUL", p)
	case strings.HasPrefix(p, "/"):
		return fmt.Sprintf("path %q is absolute; outputs must be under out/", p)
	case path.Clean(p) != p || strings.Contains(p, ".."):
		return fmt.Sprintf("path %q is not a clean relative path", p)
	case !strings.HasPrefix(p, "out/") || p == "out/":
		return fmt.Sprintf("path %q is outside the out/ directory", p)
	}
	return ""
}

type strHeap []string

func (h strHeap) Len() int           { return len(h) }
func (h strHeap) Less(i, j int) bool { return h[i] < h[j] }
func (h strHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *strHeap) Push(x any)        { *h = append(*h, x.(string)) }
func (h *strHeap) Pop() any          { o := *h; x := o[len(o)-1]; *h = o[:len(o)-1]; return x }

// topo runs Kahn's algorithm with a lexical tie-breaker. On a cycle it
// returns a witness path.
func topo(jobs map[string]*Job) ([]string, []string) {
	indeg := map[string]int{}
	children := map[string][]string{}
	for id, j := range jobs {
		indeg[id] += 0
		for _, n := range j.Needs {
			indeg[id]++
			children[n] = append(children[n], id)
		}
	}
	h := &strHeap{}
	for id, d := range indeg {
		if d == 0 {
			heap.Push(h, id)
		}
	}
	var order []string
	for h.Len() > 0 {
		id := heap.Pop(h).(string)
		order = append(order, id)
		for _, ch := range children[id] {
			indeg[ch]--
			if indeg[ch] == 0 {
				heap.Push(h, ch)
			}
		}
	}
	if len(order) == len(jobs) {
		return order, nil
	}
	return nil, cycleWitness(jobs, indeg)
}

func cycleWitness(jobs map[string]*Job, indeg map[string]int) []string {
	var rem []string
	for id, d := range indeg {
		if d > 0 {
			rem = append(rem, id)
		}
	}
	sort.Strings(rem)
	// Walk "needs" edges among remaining nodes until a node repeats.
	pos := map[string]int{}
	var walk []string
	cur := rem[0]
	for {
		if i, ok := pos[cur]; ok {
			cyc := append([]string{}, walk[i:]...)
			// Present in execution direction: dependency first.
			for a, b := 0, len(cyc)-1; a < b; a, b = a+1, b-1 {
				cyc[a], cyc[b] = cyc[b], cyc[a]
			}
			// Start at the smallest ID so the witness is stable.
			m := 0
			for k := range cyc {
				if cyc[k] < cyc[m] {
					m = k
				}
			}
			cyc = append(cyc[m:], cyc[:m]...)
			return append(cyc, cyc[0])
		}
		pos[cur] = len(walk)
		walk = append(walk, cur)
		next := ""
		for _, n := range jobs[cur].Needs {
			if indeg[n] > 0 {
				next = n
				break
			}
		}
		if next == "" {
			return rem
		}
		cur = next
	}
}

// Canonical returns the graph's canonical JSON.
func Canonical(g *Graph) []byte {
	b, _ := json.Marshal(g)
	return b
}
