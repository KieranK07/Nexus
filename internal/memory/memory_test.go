package memory

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"nexus/internal/db"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return New(database.DB)
}

func TestProfileRoundTripAndBounding(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	// Default profile is empty.
	p, err := s.Profile(ctx)
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if p.Summary != "" || len(p.Facts) != 0 {
		t.Fatalf("expected empty default profile, got %+v", p)
	}

	// Overfill facts; SaveProfile must bound to MaxFacts (newest kept).
	var facts []string
	for i := 0; i < MaxFacts+10; i++ {
		facts = append(facts, fmt.Sprintf("fact-%d", i))
	}
	if err := s.SaveProfile(ctx, Profile{Summary: "owner", Facts: facts}); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	got, _ := s.Profile(ctx)
	if len(got.Facts) != MaxFacts {
		t.Fatalf("facts bounded to %d, got %d", MaxFacts, len(got.Facts))
	}
	if got.Facts[len(got.Facts)-1] != facts[len(facts)-1] {
		t.Fatalf("bounding should keep the newest fact, got %q", got.Facts[len(got.Facts)-1])
	}
}

func TestNotesPruneKeepsRecentAndPinned(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	for i := 0; i < 20; i++ {
		if _, err := s.AddNote(ctx, fmt.Sprintf("note-%d", i), "note", false); err != nil {
			t.Fatalf("AddNote: %v", err)
		}
	}
	// Pin an old note (id 1) — it must survive pruning.
	if _, err := s.db.ExecContext(ctx, `UPDATE memory_notes SET pinned = 1 WHERE id = 1`); err != nil {
		t.Fatalf("pin: %v", err)
	}

	pruned, err := s.PruneUnpinned(ctx, 5)
	if err != nil {
		t.Fatalf("PruneUnpinned: %v", err)
	}
	// 20 notes, keep newest 5, but id 1 is pinned → 14 unpinned-old deleted.
	if pruned != 14 {
		t.Fatalf("pruned = %d, want 14", pruned)
	}
	notes, _ := s.AllNotes(ctx)
	if len(notes) != 6 { // 5 recent + 1 pinned
		t.Fatalf("remaining = %d, want 6", len(notes))
	}
	var pinnedSurvived bool
	for _, n := range notes {
		if n.ID == 1 && n.Pinned {
			pinnedSurvived = true
		}
	}
	if !pinnedSurvived {
		t.Fatal("pinned note was pruned")
	}
}

func TestAssembleStaysWithinBudget(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	if err := s.SaveProfile(ctx, Profile{
		Summary:     "Owner — builds Nexus, prefers terse answers.",
		Facts:       []string{"Runs a homelab", "Comfortable in Go/Python/TS"},
		Preferences: []string{"Dark operator-terminal UI", "Security first"},
	}); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	// Add many notes — far more than the budget can hold.
	for i := 0; i < 200; i++ {
		if _, err := s.AddNote(ctx, fmt.Sprintf("observation number %d about the day", i), "note", false); err != nil {
			t.Fatalf("AddNote: %v", err)
		}
	}

	budget := 300
	a, err := s.Assemble(ctx, budget)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if a.Text == "" {
		t.Fatal("expected a non-empty injection")
	}
	if a.Tokens > budget {
		t.Fatalf("assembled %d tokens exceeds budget %d", a.Tokens, budget)
	}
	if !strings.Contains(a.Text, "Owner profile") {
		t.Errorf("profile should always be injected first:\n%s", a.Text)
	}
	if a.Notes == 0 {
		t.Error("expected at least one note to fit in the budget")
	}
	// Sanity: it did NOT dump all 200 notes.
	if a.Notes >= 200 {
		t.Errorf("injected %d notes — assembly should be budget-bounded, not the whole history", a.Notes)
	}
}
