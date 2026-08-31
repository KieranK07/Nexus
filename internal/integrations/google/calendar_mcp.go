package google

import "context"

// Exported wrappers around the unexported calendar.go methods, for the Nexus
// MCP server (internal/mcp/mcp.go) to call directly — not over HTTP, no
// session/CSRF (the MCP endpoint has its own token gate, see mcp.go). Return
// values are `any` so the mcp package doesn't need to import this package's
// internal types; it just JSON-encodes whatever comes back.
//
// READ-ONLY ON PURPOSE. Wrappers for createEvent/updateEvent/deleteEvent/
// respondEvent were removed: MCP callers are unattended agents, and CLAUDE.md
// requires a UI confirm before an event is created or changed. The HTTP
// handlers in calendar.go still expose those writes to the browser, which is
// where the confirm lives.

func (s *Service) ListCalendars(ctx context.Context) (any, error) {
	return s.listCalendars(ctx)
}

func (s *Service) ListEvents(ctx context.Context, calID, timeMin, timeMax, query string) (any, error) {
	return s.listEvents(ctx, calID, timeMin, timeMax, query)
}

func (s *Service) GetEvent(ctx context.Context, calID, eventID string) (any, error) {
	return s.getEvent(ctx, calID, eventID)
}

func (s *Service) FreeBusy(ctx context.Context, calIDs []string, timeMin, timeMax string) (any, error) {
	return s.freeBusy(ctx, calIDs, timeMin, timeMax)
}
