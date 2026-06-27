package memory

import (
	"context"
	"fmt"
	"strings"
)

// DefaultBudget is the token ceiling for what memory injects into a system
// prompt. It is deliberately small: the compact profile plus only a handful of
// recent notes — never the whole history. ~1500 tokens leaves the bulk of the
// context window for the actual question and any live calendar/email context.
const DefaultBudget = 1500

// tokensForLen estimates tokens from a byte length (~4 chars/token). Real counts
// come back from the API's usage field; this cheap heuristic is only used to
// enforce the injection budget before the call, and errs slightly high so we
// stay under budget.
func tokensForLen(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + 3) / 4
}

// Assembled is the result of building the injected memory block.
type Assembled struct {
	Text   string // the system-prompt fragment (empty if nothing to inject)
	Tokens int    // estimated token cost of Text
	Notes  int    // how many notes were included
}

// Assemble builds the memory block to inject into a system prompt, staying
// within budget tokens. The bounded profile is always included first (it is
// capped at the store level); recent notes are then added newest-first until
// the budget would be exceeded. Returns the fragment and its estimated cost.
func (s *Store) Assemble(ctx context.Context, budget int) (Assembled, error) {
	if budget <= 0 {
		budget = DefaultBudget
	}

	profile, err := s.Profile(ctx)
	if err != nil {
		return Assembled{}, err
	}

	var b strings.Builder
	if block := profileBlock(profile); block != "" {
		b.WriteString(block)
	}

	// Pull a generous candidate set; we'll stop once the budget is hit.
	notes, err := s.RecentNotes(ctx, 30)
	if err != nil {
		return Assembled{}, err
	}

	included := 0
	if len(notes) > 0 {
		header := "\nRecent notes (newest first):\n"
		// Only commit to the notes section if at least one note fits.
		var ns strings.Builder
		for _, n := range notes {
			line := "- " + oneLine(n.Content) + "\n"
			candidate := b.Len() + ns.Len() + len(header) + len(line)
			if tokensForLen(candidate) > budget {
				break
			}
			ns.WriteString(line)
			included++
		}
		if included > 0 {
			b.WriteString(header)
			b.WriteString(ns.String())
		}
	}

	text := strings.TrimSpace(b.String())
	return Assembled{Text: text, Tokens: tokensForLen(len(text)), Notes: included}, nil
}

// profileBlock renders the bounded profile as a compact system-prompt fragment.
func profileBlock(p Profile) string {
	var b strings.Builder
	b.WriteString("Owner profile:\n")
	wrote := false
	if strings.TrimSpace(p.Summary) != "" {
		fmt.Fprintf(&b, "%s\n", strings.TrimSpace(p.Summary))
		wrote = true
	}
	for _, f := range p.Facts {
		if strings.TrimSpace(f) != "" {
			fmt.Fprintf(&b, "- %s\n", oneLine(f))
			wrote = true
		}
	}
	if len(p.Preferences) > 0 {
		b.WriteString("Preferences:\n")
		for _, pref := range p.Preferences {
			if strings.TrimSpace(pref) != "" {
				fmt.Fprintf(&b, "- %s\n", oneLine(pref))
				wrote = true
			}
		}
	}
	if !wrote {
		return ""
	}
	return b.String()
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
