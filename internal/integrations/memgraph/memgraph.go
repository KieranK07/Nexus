// Package memgraph exposes the owner's long-term memory as one graph for an
// Obsidian-style view. The single source of truth is the `mem` MCP server's
// SQLite store (~/memory-mcp/memory.db): one flat FTS5 table
// `memories(text, tags, created)`, rowid = the #id shown by recall(). Anything
// worth remembering goes into mem; Nexus only mirrors it.
//
// The store has no explicit relations, so the graph is hub-and-spoke: each
// memory is a node, each distinct tag becomes a hub node, and a memory links to
// every tag it carries. Memories that share a tag therefore cluster together.
//
// Returns {nodes, links} for a force-directed canvas in the UI.
//
// ponytail: opens + scans the whole table on every /graph hit (single-user
// store, low hundreds of rows at most). Add an mtime/poll cache only if it grows
// past trivial. Opens read-only so the live Python writer is never blocked.
package memgraph

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"
)

// Deps are the memgraph module's dependencies.
type Deps struct {
	DBPath string // mem's SQLite store; empty → ~/memory-mcp/memory.db
}

// Module implements integrations.Module.
type Module struct {
	dbPath string
}

// New builds the module. Empty path falls back to the known single-user
// location of the mem MCP server's database under the home directory.
func New(d Deps) *Module {
	p := strings.TrimSpace(d.DBPath)
	if p == "" {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, "memory-mcp", "memory.db")
		}
	}
	return &Module{dbPath: p}
}

func (m *Module) Name() string { return "memgraph" }

func (m *Module) Routes(r chi.Router) { r.Get("/graph", m.handleGraph) }

func (m *Module) Data(_ context.Context) (any, error) {
	g, _ := m.build()
	return map[string]any{"label": "MEMORY", "title": "Memory graph", "available": m.dbPath != "", "nodes": len(g.Nodes)}, nil
}

type node struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Source      string `json:"source"` // "mem" | "tag"
	Created     string `json:"created,omitempty"`
	Degree      int    `json:"degree"`
}

type link struct {
	Source string `json:"source"`
	Target string `json:"target"`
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

// build reads mem's memories table and assembles a hub-and-spoke graph:
// memory nodes plus a hub node per distinct tag, edges memory→tag.
func (m *Module) build() (graph, error) {
	g := graph{Nodes: []node{}, Links: []link{}}
	if m.dbPath == "" {
		return g, nil
	}
	// Read-only + busy timeout so we never contend with the live Python writer.
	dsn := "file:" + m.dbPath + "?mode=ro&_pragma=busy_timeout(3000)&immutable=0"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return g, err
	}
	defer db.Close()

	rows, err := db.Query("SELECT rowid, text, tags, created FROM memories ORDER BY rowid")
	if err != nil {
		return g, err
	}
	defer rows.Close()

	byID := map[string]*node{}
	var links []link
	tagCount := map[string]int{}

	for rows.Next() {
		var id int
		var text, tags, created string
		if err := rows.Scan(&id, &text, &tags, &created); err != nil {
			return g, err
		}
		mid := "m" + strconv.Itoa(id)
		n := node{
			ID: mid, Title: snippet(text), Type: "memory",
			Description: text, Source: "mem", Created: created,
		}
		nn := n
		byID[mid] = &nn

		for _, t := range strings.Fields(tags) {
			tid := "tag:" + t
			if _, ok := byID[tid]; !ok {
				byID[tid] = &node{ID: tid, Title: "#" + t, Type: "tag", Source: "tag"}
			}
			links = append(links, link{Source: mid, Target: tid})
			tagCount[tid]++
		}
	}
	if err := rows.Err(); err != nil {
		return g, err
	}

	for _, l := range links {
		g.Links = append(g.Links, l)
		byID[l.Source].Degree++
		byID[l.Target].Degree++
	}
	for _, n := range byID {
		g.Nodes = append(g.Nodes, *n)
	}
	return g, nil
}

// snippet is the node label: the first line of the memory, trimmed to a
// readable length so the canvas stays legible.
func snippet(text string) string {
	s := strings.TrimSpace(text)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 48 {
		s = strings.TrimSpace(s[:48]) + "…"
	}
	return s
}
