// Package memgraph exposes the owner's long-term memory as one graph. The single
// source of truth is the `mem` MCP server's markdown vault (~/memory-mcp/vault):
// one .md per memory, named <id>-<slug>.md, with YAML frontmatter (id, created,
// tags, supersedes) and the body as the text.
//
// The graph has two node kinds and three edge kinds:
//
//	node memory   one per .md file
//	node tag      one per tag used by >= 2 memories (singleton tags would be
//	              degree-1 pendants — noise; they ride along on the memory node's
//	              Tags field for the detail panel instead)
//	edge tag         memory -> tag hub. The structural backbone.
//	edge supersedes  from the `supersedes:` frontmatter, resolved by id. Directed.
//	edge ref         from [[slug|#N]] wikilinks in the body, resolved by the |#N
//	                 alias — never by filename, because mem renames files whenever
//	                 the text changes.
//
// Bare `#N` in body text is deliberately NOT scraped: roughly half of those are
// todo ids, prose ("the #1 tell") or deleted memories, so it would fabricate edges.
//
// Importance signals mirror what `mem` itself ranks on: `pinned` (a tag) floats to
// the top, superseded memories sink below normal ones.
//
// Returns {nodes, links} for the force-directed canvas in the UI.
package memgraph

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
)

// Deps are the memgraph module's dependencies.
type Deps struct {
	VaultPath string // mem's markdown vault; empty → ~/memory-mcp/vault
}

// Module implements integrations.Module.
type Module struct {
	vault string

	mu     sync.Mutex
	cached graph
	stamp  string // vault fingerprint the cache was built from
	warm   bool
}

// New builds the module. Empty path falls back to the known single-user
// location of the mem MCP server's vault under the home directory.
func New(d Deps) *Module {
	p := strings.TrimSpace(d.VaultPath)
	if p == "" {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, "memory-mcp", "vault")
		}
	}
	return &Module{vault: p}
}

func (m *Module) Name() string { return "memgraph" }

func (m *Module) Routes(r chi.Router) { r.Get("/graph", m.handleGraph) }

func (m *Module) Data(_ context.Context) (any, error) {
	g, _ := m.build()
	return map[string]any{"label": "MEMORY", "title": "Memory graph", "available": m.vault != "", "nodes": len(g.Nodes)}, nil
}

type node struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Type         string   `json:"type"`   // "memory" | "tag"
	Source       string   `json:"source"` // "mem" | "tag"
	Description  string   `json:"description"`
	Chars        int      `json:"chars,omitempty"` // full body length; Description is clipped
	Created      string   `json:"created,omitempty"`
	Tags         []string `json:"tags,omitempty"` // every tag, including the singletons with no hub
	Degree       int      `json:"degree"`
	Pinned       bool     `json:"pinned,omitempty"`
	Superseded   bool     `json:"superseded,omitempty"`
	SupersededBy []string `json:"supersededBy,omitempty"`
}

type link struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"` // "tag" | "supersedes" | "ref"
}

type graph struct {
	Nodes []node `json:"nodes"`
	Links []link `json:"links"`
}

func (m *Module) handleGraph(w http.ResponseWriter, _ *http.Request) {
	g, err := m.build()
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusOK) // degrade to an empty graph rather than erroring the tab
		_ = json.NewEncoder(w).Encode(map[string]any{"nodes": []node{}, "links": []link{}, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(g)
}

// memo is one parsed vault file.
type memo struct {
	id         string
	created    string
	tags       []string
	body       string
	supersedes []string
	refs       []string // memory ids referenced by [[slug|#N]] wikilinks
}

const descMax = 280 // runes shipped to the client; the panel shows a snippet, not the essay

var wikilink = regexp.MustCompile(`\[\[[^\]|]*\|#(\d+)\]\]`)

// build reads the vault and assembles the graph. The result is cached against a
// fingerprint of the directory listing (names + mtimes + sizes) so the UI's 3s
// poll doesn't re-read and re-parse ~1.3 MB of markdown twenty times a minute.
func (m *Module) build() (graph, error) {
	if m.vault == "" {
		return graph{Nodes: []node{}, Links: []link{}}, nil
	}
	entries, err := os.ReadDir(m.vault)
	if err != nil {
		return graph{Nodes: []node{}, Links: []link{}}, err
	}

	stamp := fingerprint(entries)
	m.mu.Lock()
	if m.warm && m.stamp == stamp {
		g := m.cached
		m.mu.Unlock()
		return g, nil
	}
	m.mu.Unlock()

	g := m.assemble(entries)

	m.mu.Lock()
	m.cached, m.stamp, m.warm = g, stamp, true
	m.mu.Unlock()
	return g, nil
}

// fingerprint summarises the vault's on-disk state cheaply. Any write by
// memstore changes a size or an mtime (and it renames on edit), so this misses
// nothing a full reparse would catch.
func fingerprint(entries []os.DirEntry) string {
	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b.WriteString(e.Name())
		if fi, err := e.Info(); err == nil {
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(fi.ModTime().UnixNano(), 36))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(fi.Size(), 36))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (m *Module) assemble(entries []os.DirEntry) graph {
	g := graph{Nodes: []node{}, Links: []link{}}

	// --- pass 1: parse every memory, count tag usage ---
	var memos []memo
	tagUse := map[string]int{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") || name == "todos.md" || strings.HasPrefix(name, ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(m.vault, name))
		if err != nil {
			continue
		}
		mo := parseMemo(string(raw))
		if mo.id == "" {
			continue
		}
		memos = append(memos, mo)
		seen := map[string]bool{}
		for _, t := range mo.tags {
			if !seen[t] {
				seen[t] = true
				tagUse[t]++
			}
		}
	}
	sort.Slice(memos, func(i, j int) bool { return idLess(memos[i].id, memos[j].id) })

	// --- pass 2: nodes ---
	byID := map[string]*node{}
	exists := map[string]bool{}
	for _, mo := range memos {
		exists["m"+mo.id] = true
	}
	// supersedes inverted: old id -> the ids that correct it.
	supBy := map[string][]string{}
	for _, mo := range memos {
		for _, old := range mo.supersedes {
			if exists["m"+old] {
				supBy[old] = append(supBy[old], mo.id)
			}
		}
	}

	for _, mo := range memos {
		id := "m" + mo.id
		n := &node{
			ID: id, Title: snippet(mo.body), Type: "memory", Source: "mem",
			Description: clip(mo.body, descMax), Chars: len([]rune(mo.body)),
			Created: mo.created, Tags: mo.tags,
			Pinned:       hasTag(mo.tags, "pinned"),
			SupersededBy: supBy[mo.id],
		}
		n.Superseded = len(n.SupersededBy) > 0
		byID[id] = n
	}

	// Tag hubs, but only for tags used by 2+ memories. A tag used once is a
	// degree-1 pendant that says nothing the memory's own panel doesn't.
	var tagNames []string
	for t, n := range tagUse {
		if n >= 2 {
			tagNames = append(tagNames, t)
		}
	}
	sort.Strings(tagNames)
	for _, t := range tagNames {
		id := "tag:" + t
		byID[id] = &node{ID: id, Title: "#" + t, Type: "tag", Source: "tag"}
	}

	// --- pass 3: links ---
	seenEdge := map[string]bool{} // undirected dedupe across kinds; supersedes wins
	add := func(src, dst, kind string) {
		if src == dst || byID[src] == nil || byID[dst] == nil {
			return
		}
		key := src + "\x00" + dst
		rev := dst + "\x00" + src
		if seenEdge[key] || seenEdge[rev] {
			return
		}
		seenEdge[key] = true
		g.Links = append(g.Links, link{Source: src, Target: dst, Kind: kind})
	}
	// supersedes first so an explicit correction is never shadowed by a wikilink.
	for _, mo := range memos {
		for _, old := range mo.supersedes {
			add("m"+mo.id, "m"+old, "supersedes")
		}
	}
	for _, mo := range memos {
		for _, ref := range mo.refs {
			add("m"+mo.id, "m"+ref, "ref")
		}
	}
	for _, mo := range memos {
		seen := map[string]bool{}
		for _, t := range mo.tags {
			if tagUse[t] < 2 || seen[t] {
				continue
			}
			seen[t] = true
			add("m"+mo.id, "tag:"+t, "tag")
		}
	}

	for _, l := range g.Links {
		byID[l.Source].Degree++
		byID[l.Target].Degree++
	}

	// Deterministic node order: memories by numeric id, then tag hubs by name.
	// A map range here would reshuffle the response on every request.
	for _, mo := range memos {
		g.Nodes = append(g.Nodes, *byID["m"+mo.id])
	}
	for _, t := range tagNames {
		g.Nodes = append(g.Nodes, *byID["tag:"+t])
	}
	return g
}

func idLess(a, b string) bool {
	ai, aerr := strconv.Atoi(a)
	bi, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		return ai < bi
	}
	return a < b
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

// parseMemo pulls id/created/tags/supersedes out of a memory file's leading YAML
// block plus the body and its wikilink targets. Tolerates block-list or inline
// `[a, b]` lists; an empty id means "not a memory file, skip it".
func parseMemo(raw string) memo {
	var mo memo
	if !strings.HasPrefix(raw, "---") {
		return mo
	}
	idx := strings.Index(raw, "\n---")
	if idx < 0 {
		return mo
	}
	head := raw[3:idx]
	// Only the frontmatter fence's own newline is stripped. Trimming "-" too
	// would eat a body that opens with a markdown list item.
	body := strings.TrimLeft(raw[idx+4:], "\n")
	mo.body = strings.TrimSpace(body)

	var key string
	for _, line := range strings.Split(head, "\n") {
		trimmed := strings.TrimSpace(line)
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		if indented && strings.HasPrefix(trimmed, "- ") {
			switch key {
			case "tags":
				mo.tags = append(mo.tags, strings.TrimSpace(trimmed[2:]))
				continue
			case "supersedes":
				mo.supersedes = append(mo.supersedes, strings.TrimSpace(trimmed[2:]))
				continue
			}
		}
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "id":
			mo.id = val
		case "created":
			mo.created = val
		case "tags":
			mo.tags = append(mo.tags, listFields(val)...)
		case "supersedes":
			mo.supersedes = append(mo.supersedes, listFields(val)...)
		}
	}

	seen := map[string]bool{}
	for _, m := range wikilink.FindAllStringSubmatch(mo.body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			mo.refs = append(mo.refs, m[1])
		}
	}
	return mo
}

// listFields splits an inline YAML list (`[a, b]`) or a bare space-separated run.
func listFields(val string) []string {
	if val == "" {
		return nil
	}
	var out []string
	for _, t := range strings.FieldsFunc(strings.Trim(val, "[]"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// snippet is the node label: the first line of the memory, trimmed to a
// readable length so the canvas stays legible.
func snippet(text string) string {
	s := strings.TrimSpace(text)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return clip(s, 48)
}

// clip truncates on rune boundaries so the JSON never carries a split codepoint.
func clip(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max])) + "…"
}
