package assistant

import (
	"context"
	"path/filepath"
	"testing"

	"nexus/internal/audit"
	"nexus/internal/claude"
	"nexus/internal/db"
	"nexus/internal/memory"
)

func TestSplitProposal(t *testing.T) {
	cases := []struct {
		name, in, wantAnswer, wantProposal string
	}{
		{"no proposal", "Just an answer.", "Just an answer.", ""},
		{
			"trailing remember",
			"Sydney is 2 hours ahead.\nREMEMBER: owner is in Brisbane.",
			"Sydney is 2 hours ahead.",
			"owner is in Brisbane.",
		},
		{
			"remember after blank line",
			"Answer line.\n\nREMEMBER: prefers metric units",
			"Answer line.",
			"prefers metric units",
		},
		{
			"remember not last is ignored",
			"REMEMBER: not a real proposal\nmore text after",
			"REMEMBER: not a real proposal\nmore text after",
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ans, prop := splitProposal(tc.in)
			if ans != tc.wantAnswer || prop != tc.wantProposal {
				t.Fatalf("splitProposal(%q) = (%q, %q), want (%q, %q)",
					tc.in, ans, prop, tc.wantAnswer, tc.wantProposal)
			}
		})
	}
}

func TestSplitEmail(t *testing.T) {
	subj, body := splitEmail("Subject: Lunch?\n\nAre you free Thursday?")
	if subj != "Lunch?" || body != "Are you free Thursday?" {
		t.Fatalf("got subject=%q body=%q", subj, body)
	}
	// Missing subject line → everything is body.
	subj, body = splitEmail("Hello there, no subject here.")
	if subj != "" || body != "Hello there, no subject here." {
		t.Fatalf("got subject=%q body=%q", subj, body)
	}
}

// TestSummarizePrunesWithoutClaude proves the summarizer bounds the notes table
// even when Claude is unavailable (no fold, prune only).
func TestSummarizePrunesWithoutClaude(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	mem := memory.New(database.DB)
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if _, err := mem.AddNote(ctx, "obs", "note", false); err != nil {
			t.Fatalf("AddNote: %v", err)
		}
	}

	m := New(Deps{
		Claude: claude.New("", audit.New(database.DB)), // unavailable
		Memory: mem,
		Audit:  audit.New(database.DB),
		Owner:  "Tester",
	})
	if err := m.Summarize(ctx); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	n, _ := mem.CountNotes(ctx)
	if n != keepRecentNotes {
		t.Fatalf("after summarize notes = %d, want %d (pruned to recent)", n, keepRecentNotes)
	}
}
