package memgraph

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// seedDB writes a memory.db shaped like the mem MCP server's store.
func seedDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE VIRTUAL TABLE memories USING fts5(text, tags, created UNINDEXED)"); err != nil {
		t.Fatal(err)
	}
	rows := []struct{ text, tags, created string }{
		{"Sample profile from Virginia.\nMore detail here.", "personal profile", "2026-06-26"},
		{"Nexus is a private dashboard.", "nexus project", "2026-06-27"},
		{"ARID is a DOE-funded RAG pipeline.", "project", "2026-06-27"},
	}
	for _, r := range rows {
		if _, err := db.Exec("INSERT INTO memories(text, tags, created) VALUES (?, ?, ?)", r.text, r.tags, r.created); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestBuildGraph(t *testing.T) {
	g, err := New(Deps{DBPath: seedDB(t)}).build()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	// 3 memories + 4 distinct tag hubs (personal, profile, nexus, project)
	if len(g.Nodes) != 7 {
		t.Fatalf("nodes = %d, want 7 (%v)", len(g.Nodes), byID)
	}
	if byID["m1"].Type != "memory" || byID["m1"].Source != "mem" {
		t.Fatalf("m1 wrong: %+v", byID["m1"])
	}
	if byID["m1"].Title != "Sample profile from Virginia." {
		t.Fatalf("m1 title (first line) = %q", byID["m1"].Title)
	}
	if byID["m1"].Created != "2026-06-26" {
		t.Fatalf("m1 created = %q", byID["m1"].Created)
	}
	if byID["tag:project"].Type != "tag" {
		t.Fatalf("tag:project wrong: %+v", byID["tag:project"])
	}
	// nexus(m2) and project(m2,m3) tags shared → project hub has degree 2
	if byID["tag:project"].Degree != 2 {
		t.Fatalf("tag:project degree = %d, want 2", byID["tag:project"].Degree)
	}
	// m1 carries 2 tags
	if byID["m1"].Degree != 2 {
		t.Fatalf("m1 degree = %d, want 2", byID["m1"].Degree)
	}
	// total edges = sum of tags per memory = 2+2+1 = 5
	if len(g.Links) != 5 {
		t.Fatalf("links = %d, want 5 (%v)", len(g.Links), g.Links)
	}
}

func TestMissingDB(t *testing.T) {
	// A missing/unopenable store degrades to an empty graph, not an error path
	// that breaks the tab. (build returns err; handler swallows it.)
	_, err := New(Deps{DBPath: filepath.Join(t.TempDir(), "nope.db")}).build()
	if err == nil {
		t.Fatal("expected error opening missing db (handler degrades it to empty)")
	}
}
