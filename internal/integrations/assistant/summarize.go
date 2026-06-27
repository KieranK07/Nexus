package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"nexus/internal/audit"
	"nexus/internal/claude"
	"nexus/internal/memory"
)

const summarizeTimeout = 60 * time.Second

// Summarize folds accumulated notes into the curated profile and prunes the
// notes table so memory stays bounded. It runs weekly via the Scheduler seam
// (and is safe to call manually).
//
// With Claude available it asks the model to merge the current profile and the
// notes into an updated compact profile (durable facts/preferences only), then
// prunes the folded notes. Without Claude it skips the fold and just prunes —
// memory still can't grow without bound. Pinned notes are always kept.
func (m *Module) Summarize(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, summarizeTimeout)
	defer cancel()

	notes, err := m.mem.AllNotes(ctx)
	if err != nil {
		return err
	}
	if len(notes) == 0 {
		return nil
	}

	folded := false
	if m.claude.Available() {
		if err := m.foldIntoProfile(ctx, notes); err != nil {
			// A fold failure must not block pruning; log via audit and continue.
			m.audit.LogEvent(ctx, audit.EventStateChange, "memory summarize: fold skipped ("+err.Error()+")")
		} else {
			folded = true
		}
	}

	pruned, err := m.mem.PruneUnpinned(ctx, keepRecentNotes)
	if err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventStateChange,
		fmt.Sprintf("memory summarized (folded=%t notes=%d pruned=%d)", folded, len(notes), pruned))
	return nil
}

// foldIntoProfile asks Claude to merge the current profile + notes into an
// updated compact profile, and saves the result (bounded by the store).
func (m *Module) foldIntoProfile(ctx context.Context, notes []memory.Note) error {
	current, err := m.mem.Profile(ctx)
	if err != nil {
		return err
	}
	currentJSON, _ := json.Marshal(current)

	var nb strings.Builder
	for _, n := range notes {
		nb.WriteString("- ")
		nb.WriteString(oneLine(n.Content))
		nb.WriteByte('\n')
	}

	sys := "You maintain a compact long-term profile of the owner for a personal assistant. " +
		"Merge the new notes into the existing profile, keeping ONLY durable facts and " +
		"preferences (drop one-off/ephemeral items). Be concise. Respond with ONLY a JSON " +
		"object of the form {\"summary\":\"...\",\"facts\":[\"...\"],\"preferences\":[\"...\"]} " +
		"and nothing else."
	user := "Existing profile JSON:\n" + string(currentJSON) + "\n\nNew notes:\n" + nb.String()

	res, err := m.claude.Complete(ctx, claude.Request{
		System:    sys,
		Messages:  []claude.Message{{Role: "user", Content: user}},
		Model:     claude.ModelEscalate, // summarization benefits from the stronger model
		MaxTokens: 1024,
	})
	if err != nil {
		return err
	}

	updated, err := parseProfileJSON(res.Text)
	if err != nil {
		return err
	}
	return m.mem.SaveProfile(ctx, updated)
}

// parseProfileJSON extracts the first {...} object from the model's reply and
// decodes it, tolerating any stray prose around it.
func parseProfileJSON(text string) (memory.Profile, error) {
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start < 0 || end <= start {
		return memory.Profile{}, fmt.Errorf("no JSON object in model reply")
	}
	var p memory.Profile
	if err := json.Unmarshal([]byte(text[start:end+1]), &p); err != nil {
		return memory.Profile{}, err
	}
	return p, nil
}

// oneLine collapses whitespace so a note fits on a single bullet.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
