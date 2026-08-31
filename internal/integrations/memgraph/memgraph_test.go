package memgraph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memFile is one seeded vault entry, shaped exactly like memstore.write_memory
// writes them: the filename is <id>-<slug>.md, never <id>.md.
type memFile struct {
	id         string
	created    string
	tags       []string
	supersedes []string
	text       string
}

// seedVault writes a markdown vault shaped like the mem MCP server's store.
func seedVault(t *testing.T, files ...memFile) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		var b strings.Builder
		b.WriteString("---\nid: " + f.id + "\ncreated: " + f.created + "\n")
		if len(f.tags) > 0 {
			b.WriteString("tags:\n")
			for _, tag := range f.tags {
				b.WriteString("  - " + tag + "\n")
			}
		}
		if len(f.supersedes) > 0 {
			b.WriteString("supersedes:\n")
			for _, s := range f.supersedes {
				b.WriteString("  - " + s + "\n")
			}
		}
		b.WriteString("---\n\n" + f.text + "\n")
		slug := strings.ToLower(strings.ReplaceAll(f.text, " ", "-"))
		if len(slug) > 20 {
			slug = slug[:20]
		}
		name := f.id + "-" + strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				return r
			}
			return -1
		}, slug) + ".md"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// todos.md, a dotfile and a frontmatter-less note must all be ignored.
	_ = os.WriteFile(filepath.Join(dir, "todos.md"), []byte("- [ ] do a thing ^t1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".mem"), []byte("cache"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "scratch.md"), []byte("just a loose note, no frontmatter\n"), 0o644)
	return dir
}

func defaultVault(t *testing.T) string {
	return seedVault(t,
		memFile{id: "1", created: "2026-06-26", tags: []string{"personal", "profile"},
			text: "Sample profile from Virginia.\nMore detail here."},
		memFile{id: "2", created: "2026-06-27", tags: []string{"nexus", "project"},
			text: "Nexus is a private dashboard."},
		memFile{id: "3", created: "2026-06-27", tags: []string{"project", "nexus", "pinned"},
			text: "ARID is a DOE-funded RAG pipeline."},
		memFile{id: "4", created: "2026-06-28", tags: []string{"project"}, supersedes: []string{"2", "99"},
			text: "Correction to [[1-sample-profile-from|#1]]: Nexus is loopback only. Also [[1-sample|#1]] again."},
	)
}

func graphOf(t *testing.T, dir string) (map[string]node, []link) {
	t.Helper()
	g, err := New(Deps{VaultPath: dir}).build()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	return byID, g.Links
}

func TestNodes(t *testing.T) {
	byID, _ := graphOf(t, defaultVault(t))

	// 4 memories + 2 shared tag hubs (project x3, nexus x2). personal/profile/
	// pinned are used once each and must NOT become pendant hubs.
	if len(byID) != 6 {
		t.Fatalf("nodes = %d, want 6 (%v)", len(byID), keys(byID))
	}
	for _, singleton := range []string{"tag:personal", "tag:profile", "tag:pinned"} {
		if _, ok := byID[singleton]; ok {
			t.Fatalf("%s is used by one memory and must not be a hub node", singleton)
		}
	}
	if _, ok := byID["tag:project"]; !ok {
		t.Fatal("tag:project is used by 3 memories and must be a hub")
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
	// Singleton tags survive on the memory itself, for the detail panel.
	if got := strings.Join(byID["m1"].Tags, " "); got != "personal profile" {
		t.Fatalf("m1 tags = %q, want all tags including singletons", got)
	}
	if _, ok := byID["mscratch"]; ok {
		t.Fatal("a frontmatter-less .md must be skipped")
	}
}

func TestImportanceSignals(t *testing.T) {
	byID, _ := graphOf(t, defaultVault(t))

	if !byID["m3"].Pinned {
		t.Fatal("m3 carries the pinned tag and must be flagged Pinned")
	}
	if byID["m1"].Pinned {
		t.Fatal("m1 is not pinned")
	}
	// m4 supersedes m2 → m2 is the superseded one, m4 is not.
	if !byID["m2"].Superseded || strings.Join(byID["m2"].SupersededBy, ",") != "4" {
		t.Fatalf("m2 superseded flags wrong: %+v", byID["m2"])
	}
	if byID["m4"].Superseded {
		t.Fatalf("m4 is the correction, not the superseded memory: %+v", byID["m4"])
	}
}

func TestLinks(t *testing.T) {
	_, links := graphOf(t, defaultVault(t))

	kinds := map[string]int{}
	set := map[string]string{}
	for _, l := range links {
		kinds[l.Kind]++
		set[l.Source+"->"+l.Target] = l.Kind
	}
	// tag edges: m1 has no shared tag, m2 {nexus,project}, m3 {nexus,project},
	// m4 {project} = 5.
	if kinds["tag"] != 5 {
		t.Fatalf("tag edges = %d, want 5 (%v)", kinds["tag"], set)
	}
	// supersedes: m4->m2 resolves; m4->m99 dangles and must be dropped.
	if kinds["supersedes"] != 1 || set["m4->m2"] != "supersedes" {
		t.Fatalf("supersedes edges = %v, want exactly m4->m2", set)
	}
	// wikilinks: two [[...|#1]] in m4's body, deduped to one ref edge, resolved
	// by the |#N alias (neither slug matches a real filename).
	if kinds["ref"] != 1 || set["m4->m1"] != "ref" {
		t.Fatalf("ref edges = %v, want exactly m4->m1", set)
	}
	if len(links) != 7 {
		t.Fatalf("links = %d, want 7 (%v)", len(links), set)
	}
}

func TestDegrees(t *testing.T) {
	byID, _ := graphOf(t, defaultVault(t))

	// project hub: m2, m3, m4.
	if byID["tag:project"].Degree != 3 {
		t.Fatalf("tag:project degree = %d, want 3", byID["tag:project"].Degree)
	}
	// m1 has no shared tags, one inbound ref.
	if byID["m1"].Degree != 1 {
		t.Fatalf("m1 degree = %d, want 1", byID["m1"].Degree)
	}
	// m4: project tag + supersedes m2 + ref m1.
	if byID["m4"].Degree != 3 {
		t.Fatalf("m4 degree = %d, want 3", byID["m4"].Degree)
	}
}

func TestBodyStartingWithListItem(t *testing.T) {
	dir := seedVault(t, memFile{id: "1", created: "2026-06-26", tags: []string{"a"},
		text: "- first bullet\n- second bullet"})
	byID, _ := graphOf(t, dir)
	if got := byID["m1"].Title; got != "- first bullet" {
		t.Fatalf("body opening with a list item was mangled: %q", got)
	}
}

func TestDescriptionIsClipped(t *testing.T) {
	long := strings.Repeat("x", 5000)
	dir := seedVault(t, memFile{id: "1", created: "2026-06-26", tags: []string{"a"}, text: long})
	byID, _ := graphOf(t, dir)
	n := byID["m1"]
	if len([]rune(n.Description)) > descMax+1 {
		t.Fatalf("description = %d runes, want <= %d", len([]rune(n.Description)), descMax+1)
	}
	if n.Chars != 5000 {
		t.Fatalf("chars = %d, want the full 5000", n.Chars)
	}
}

func TestInlineListTags(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []string{
		"---\nid: 1\ncreated: 2026-06-26\ntags: [alpha, beta]\n---\n\nfirst\n",
		"---\nid: 2\ncreated: 2026-06-26\ntags: alpha beta\n---\n\nsecond\n",
	} {
		id := string(s[8])
		if err := os.WriteFile(filepath.Join(dir, id+"-note.md"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	byID, links := graphOf(t, dir)
	if _, ok := byID["tag:alpha"]; !ok {
		t.Fatalf("inline-list tags not parsed (%v)", keys(byID))
	}
	if len(links) != 4 {
		t.Fatalf("links = %d, want 4 (both notes on both shared tags)", len(links))
	}
}

func TestDeterministicOrder(t *testing.T) {
	dir := defaultVault(t)
	m := New(Deps{VaultPath: dir})
	first, _ := m.build()
	// A fresh module, so the cache can't be what makes the order stable.
	second, _ := New(Deps{VaultPath: dir}).build()
	if len(first.Nodes) != len(second.Nodes) {
		t.Fatal("node count changed between builds")
	}
	for i := range first.Nodes {
		if first.Nodes[i].ID != second.Nodes[i].ID {
			t.Fatalf("node order is not deterministic at %d: %s vs %s", i, first.Nodes[i].ID, second.Nodes[i].ID)
		}
	}
	// Memories sort numerically before the tag hubs.
	if first.Nodes[0].ID != "m1" || first.Nodes[3].ID != "m4" || first.Nodes[4].Type != "tag" {
		t.Fatalf("order = %v", ids(first.Nodes))
	}
}

func TestCacheInvalidatesOnWrite(t *testing.T) {
	dir := defaultVault(t)
	m := New(Deps{VaultPath: dir})
	before, _ := m.build()
	if err := os.WriteFile(filepath.Join(dir, "5-new-memory.md"),
		[]byte("---\nid: 5\ncreated: 2026-06-29\ntags:\n  - project\n---\n\nA new memory.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, _ := m.build()
	if len(after.Nodes) != len(before.Nodes)+1 {
		t.Fatalf("cache did not invalidate: %d nodes before, %d after", len(before.Nodes), len(after.Nodes))
	}
}

func TestMissingVault(t *testing.T) {
	// A missing/unreadable vault degrades to an empty graph, not an error path
	// that breaks the tab. (build returns err; handler swallows it.)
	_, err := New(Deps{VaultPath: filepath.Join(t.TempDir(), "nope")}).build()
	if err == nil {
		t.Fatal("expected error reading missing vault (handler degrades it to empty)")
	}
}

func keys(m map[string]node) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func ids(ns []node) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}
