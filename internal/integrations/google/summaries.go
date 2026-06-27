package google

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CalendarSummary returns a compact one-line summary of upcoming events for the
// morning briefing, or "" when Google isn't connected (so the briefing degrades
// gracefully instead of erroring).
func (s *Service) CalendarSummary(ctx context.Context) (string, error) {
	if s.mgr.state() != stateConnected {
		return "", nil
	}
	events, err := s.fetchEvents(ctx)
	if err != nil {
		if errors.Is(err, errReconnect) {
			return "", nil
		}
		return "", err
	}
	if len(events) == 0 {
		return "nothing scheduled this week", nil
	}
	parts := make([]string, 0, len(events))
	for _, ev := range events {
		parts = append(parts, fmt.Sprintf("%s %s %s", ev.Day, ev.When, ev.Summary))
	}
	return strings.Join(parts, "; "), nil
}

// EmailSummary returns a compact one-line unread summary for the morning
// briefing, or "" when Google isn't connected.
func (s *Service) EmailSummary(ctx context.Context) (string, error) {
	if s.mgr.state() != stateConnected {
		return "", nil
	}
	unread, msgs, err := s.fetchGmail(ctx)
	if err != nil {
		if errors.Is(err, errReconnect) {
			return "", nil
		}
		return "", err
	}
	if unread == 0 {
		return "inbox clear", nil
	}
	subjects := make([]string, 0, len(msgs))
	for _, m := range msgs {
		subjects = append(subjects, fmt.Sprintf("%s — %s", m.From, m.Subject))
	}
	out := fmt.Sprintf("%d unread", unread)
	if len(subjects) > 0 {
		out += ": " + strings.Join(subjects, "; ")
	}
	return out, nil
}
