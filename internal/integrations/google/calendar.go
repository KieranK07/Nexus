package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

const (
	calendarAPIBase = "https://www.googleapis.com/calendar/v3"
	calendarBase    = calendarAPIBase + "/calendars/primary/events"
	calendarMaxN    = 10
	calendarRangeN  = 250
	calendarReqMax  = 16 * 1024
)

// errInvalidInput marks a validation failure (bad/missing args) as opposed to an
// upstream Google API failure, so callers (HTTP handlers, MCP tool calls) can
// tell "you gave me something wrong" apart from "Google/network failed".
var errInvalidInput = errors.New("invalid calendar input")

// eventsURL builds the events collection URL for a given calendar id.
func eventsURL(calID string) string {
	if calID == "" {
		calID = "primary"
	}
	return calendarAPIBase + "/calendars/" + url.PathEscape(calID) + "/events"
}

// calendarErr maps a Google API error to an HTTP response (see gmailErr).
func calendarErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotConnected) || errors.Is(err, errReconnect) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Google not connected"})
		return
	}
	if errors.Is(err, errInvalidInput) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": "calendar request failed"})
}

// calendarModule is the Calendar integrations.Module: a today+this-week glance
// card plus the calendar picker/events/create routes. Events are only ever
// created through an explicit confirm action in the UI — never silently.
type calendarModule struct{ svc *Service }

func (m *calendarModule) Name() string { return "calendar" }

func (m *calendarModule) Routes(r chi.Router) {
	// Behind session + CSRF (mounted in the protected group). The explicit
	// confirm is enforced by the UI; this endpoint is the direct user action.
	r.Get("/calendars", m.handleListCalendars) // the calendar picker (calendar.readonly)
	r.Get("/events", m.handleListEvents)        // events over a range (full view)
	r.Post("/events", m.handleCreateEvent)
}

func (m *calendarModule) Data(ctx context.Context) (any, error) {
	return m.svc.calendarCard(ctx)
}

// calendarCardData is the specialized payload the CalendarCard renderer consumes.
type calendarCardData struct {
	Label    string     `json:"label"`
	Title    string     `json:"title"`
	State    connState  `json:"state"`
	Events   []calEvent `json:"events,omitempty"`
	Provider string     `json:"provider"`
}

type calEvent struct {
	Summary string `json:"summary"`
	Day     string `json:"day"`  // "Today" or weekday name
	When    string `json:"when"` // "All day" or "15:04"
	AllDay  bool   `json:"allDay"`
}

func (s *Service) calendarCard(ctx context.Context) (any, error) {
	base := calendarCardData{Label: "CALENDAR", Title: "Calendar", Provider: "google"}

	switch s.mgr.state() {
	case stateDisconnected:
		base.State = stateDisconnected
		return base, nil
	case stateReconnect:
		base.State = stateReconnect
		return base, nil
	}

	events, err := s.fetchEvents(ctx)
	if err != nil {
		if errors.Is(err, errReconnect) {
			base.State = stateReconnect
			return base, nil
		}
		return nil, err // transient → dashboard skip+log
	}
	base.State = stateConnected
	base.Events = events
	return base, nil
}

// fetchEvents lists events from now through the end of the current week.
func (s *Service) fetchEvents(ctx context.Context) ([]calEvent, error) {
	now := time.Now()
	timeMin := now.Format(time.RFC3339)
	timeMax := endOfWeek(now).Format(time.RFC3339)

	q := url.Values{}
	q.Set("timeMin", timeMin)
	q.Set("timeMax", timeMax)
	q.Set("singleEvents", "true")
	q.Set("orderBy", "startTime")
	q.Set("maxResults", fmt.Sprintf("%d", calendarMaxN))

	var resp struct {
		Items []struct {
			Summary string `json:"summary"`
			Start   struct {
				DateTime string `json:"dateTime"`
				Date     string `json:"date"`
			} `json:"start"`
		} `json:"items"`
	}
	if err := s.apiGet(ctx, calendarBase+"?"+q.Encode(), &resp); err != nil {
		return nil, err
	}

	events := make([]calEvent, 0, len(resp.Items))
	for _, it := range resp.Items {
		ev := calEvent{Summary: it.Summary}
		if ev.Summary == "" {
			ev.Summary = "(no title)"
		}
		if it.Start.Date != "" { // all-day event
			if d, err := time.Parse("2006-01-02", it.Start.Date); err == nil {
				ev.Day = dayLabel(d, now)
			}
			ev.When = "All day"
			ev.AllDay = true
		} else if t, err := time.Parse(time.RFC3339, it.Start.DateTime); err == nil {
			t = t.Local()
			ev.Day = dayLabel(t, now)
			ev.When = t.Format("15:04")
		}
		events = append(events, ev)
	}
	return events, nil
}

// endOfWeek returns 23:59:59 on the upcoming Sunday (weeks start Monday).
func endOfWeek(now time.Time) time.Time {
	daysUntilSun := (7 - int(now.Weekday())) % 7 // Sunday==0
	end := now.AddDate(0, 0, daysUntilSun)
	return time.Date(end.Year(), end.Month(), end.Day(), 23, 59, 59, 0, now.Location())
}

// dayLabel renders "Today" for the current date, else the weekday + date
// (e.g. "Sun Jun 28"). The explicit date matters for the morning briefing: a
// bare weekday let the model misread an upcoming event as happening today.
func dayLabel(t, now time.Time) string {
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "Today"
	}
	return t.Format("Mon Jan 2")
}

// --- full calendar view + actions (calendar.readonly + calendar.events) -----
// Every method below is called from two places: the dashboard's HTTP handlers
// (session+CSRF gated) and the Nexus MCP server (internal/mcp, see
// calendar_mcp.go) — one implementation, two callers, so they can never drift.

type calendarInfo struct {
	ID              string `json:"id"`
	Summary         string `json:"summary"`
	BackgroundColor string `json:"backgroundColor,omitempty"`
	Primary         bool   `json:"primary,omitempty"`
	Selected        bool   `json:"selected,omitempty"`
}

func (s *Service) listCalendars(ctx context.Context) ([]calendarInfo, error) {
	var resp struct {
		Items []calendarInfo `json:"items"`
	}
	if err := s.apiGet(ctx, calendarAPIBase+"/users/me/calendarList", &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

// handleListCalendars returns the user's calendars for the picker.
func (m *calendarModule) handleListCalendars(w http.ResponseWriter, r *http.Request) {
	cals, err := m.svc.listCalendars(r.Context())
	if err != nil {
		calendarErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calendars": cals})
}

type calTime struct {
	DateTime string `json:"dateTime"`
	Date     string `json:"date"`
}

type calAttendee struct {
	Email          string `json:"email"`
	Self           bool   `json:"self,omitempty"`
	ResponseStatus string `json:"responseStatus,omitempty"`
}

// rawEvent mirrors the subset of Google's event resource we read/write.
type rawEvent struct {
	ID          string        `json:"id"`
	Summary     string        `json:"summary"`
	Description string        `json:"description"`
	Location    string        `json:"location"`
	Start       calTime       `json:"start"`
	End         calTime       `json:"end"`
	Attendees   []calAttendee `json:"attendees"`
	HTMLLink    string        `json:"htmlLink"`
}

func (it rawEvent) toFull(calID string) calEventFull {
	ev := calEventFull{
		ID: it.ID, Summary: it.Summary, Description: it.Description,
		Location: it.Location, CalendarID: calID, Attendees: it.Attendees, HTMLLink: it.HTMLLink,
	}
	if ev.Summary == "" {
		ev.Summary = "(no title)"
	}
	if it.Start.Date != "" {
		ev.Start, ev.End, ev.AllDay = it.Start.Date, it.End.Date, true
	} else {
		ev.Start, ev.End = it.Start.DateTime, it.End.DateTime
	}
	return ev
}

type calEventFull struct {
	ID          string        `json:"id"`
	Summary     string        `json:"summary"`
	Description string        `json:"description,omitempty"`
	Location    string        `json:"location,omitempty"`
	Start       string        `json:"start"` // RFC3339, or YYYY-MM-DD for all-day
	End         string        `json:"end"`
	AllDay      bool          `json:"allDay"`
	CalendarID  string        `json:"calendarId"`
	Attendees   []calAttendee `json:"attendees,omitempty"`
	HTMLLink    string        `json:"htmlLink,omitempty"`
}

// listEvents lists events on one calendar between timeMin and timeMax (RFC3339,
// either may be empty for an open bound). query, when non-empty, does a free-text
// search (Google's `q` param matches summary/description/location/attendees) —
// the same call backs both "list" and "search" at the MCP layer. Recurring
// events are expanded (singleEvents) and ordered by start.
func (s *Service) listEvents(ctx context.Context, calID, timeMin, timeMax, query string) ([]calEventFull, error) {
	q := url.Values{}
	q.Set("singleEvents", "true")
	q.Set("orderBy", "startTime")
	q.Set("maxResults", fmt.Sprintf("%d", calendarRangeN))
	if timeMin != "" {
		q.Set("timeMin", timeMin)
	}
	if timeMax != "" {
		q.Set("timeMax", timeMax)
	}
	if query != "" {
		q.Set("q", query)
	}

	var resp struct {
		Items []rawEvent `json:"items"`
	}
	if err := s.apiGet(ctx, eventsURL(calID)+"?"+q.Encode(), &resp); err != nil {
		return nil, err
	}

	events := make([]calEventFull, 0, len(resp.Items))
	for _, it := range resp.Items {
		events = append(events, it.toFull(calID))
	}
	return events, nil
}

// handleListEvents lists events on one calendar between timeMin and timeMax.
func (m *calendarModule) handleListEvents(w http.ResponseWriter, r *http.Request) {
	calID := r.URL.Query().Get("calendarId")
	events, err := m.svc.listEvents(r.Context(), calID, r.URL.Query().Get("timeMin"), r.URL.Query().Get("timeMax"), "")
	if err != nil {
		calendarErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// getEvent fetches a single event by id.
func (s *Service) getEvent(ctx context.Context, calID, eventID string) (calEventFull, error) {
	if eventID == "" {
		return calEventFull{}, fmt.Errorf("%w: eventId is required", errInvalidInput)
	}
	var raw rawEvent
	if err := s.apiGet(ctx, eventsURL(calID)+"/"+url.PathEscape(eventID), &raw); err != nil {
		return calEventFull{}, err
	}
	return raw.toFull(calID), nil
}

type freeBusyRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// freeBusy reports busy time ranges across one or more calendars. calIDs
// defaults to ["primary"] when empty.
func (s *Service) freeBusy(ctx context.Context, calIDs []string, timeMin, timeMax string) (map[string][]freeBusyRange, error) {
	if timeMin == "" || timeMax == "" {
		return nil, fmt.Errorf("%w: timeMin and timeMax are required", errInvalidInput)
	}
	if len(calIDs) == 0 {
		calIDs = []string{"primary"}
	}
	items := make([]map[string]string, 0, len(calIDs))
	for _, id := range calIDs {
		items = append(items, map[string]string{"id": id})
	}
	body := map[string]any{"timeMin": timeMin, "timeMax": timeMax, "items": items}

	var resp struct {
		Calendars map[string]struct {
			Busy []freeBusyRange `json:"busy"`
		} `json:"calendars"`
	}
	if err := s.apiPostJSON(ctx, calendarAPIBase+"/freeBusy", body, &resp); err != nil {
		return nil, err
	}
	out := make(map[string][]freeBusyRange, len(resp.Calendars))
	for id, c := range resp.Calendars {
		out[id] = c.Busy
	}
	return out, nil
}

// --- event creation (calendar.events) — explicit confirm in the UI ---

// createEvent creates a timed event. end defaults to one hour after start when
// empty/unparseable.
func (s *Service) createEvent(ctx context.Context, calID, summary, description, startStr, endStr string) (calEventFull, error) {
	if strings.TrimSpace(summary) == "" {
		return calEventFull{}, fmt.Errorf("%w: summary is required", errInvalidInput)
	}
	start, err := time.Parse(time.RFC3339, startStr)
	if err != nil {
		return calEventFull{}, fmt.Errorf("%w: start must be RFC3339 (e.g. 2026-06-15T14:00:00Z)", errInvalidInput)
	}
	end, err := time.Parse(time.RFC3339, endStr)
	if err != nil {
		end = start.Add(time.Hour)
	}

	payload := map[string]any{
		"summary":     summary,
		"description": description,
		"start":       map[string]string{"dateTime": start.Format(time.RFC3339)},
		"end":         map[string]string{"dateTime": end.Format(time.RFC3339)},
	}

	var created rawEvent
	if err := s.apiPostJSON(ctx, eventsURL(calID), payload, &created); err != nil {
		return calEventFull{}, err
	}
	s.audit.LogEvent(ctx, audit.EventStateChange, "calendar event created")
	return created.toFull(calID), nil
}

func (m *calendarModule) handleCreateEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Summary     string `json:"summary"`
		Description string `json:"description"`
		Start       string `json:"start"` // RFC3339
		End         string `json:"end"`   // RFC3339
		CalendarID  string `json:"calendarId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, calendarReqMax)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ev, err := m.svc.createEvent(r.Context(), body.CalendarID, body.Summary, body.Description, body.Start, body.End)
	if err != nil {
		calendarErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ev.ID})
}

// --- event update / delete / RSVP (calendar.events) -------------------------

// updateEvent patches only the supplied (non-empty) fields of an existing event.
func (s *Service) updateEvent(ctx context.Context, calID, eventID, summary, description, startStr, endStr string) (calEventFull, error) {
	if eventID == "" {
		return calEventFull{}, fmt.Errorf("%w: eventId is required", errInvalidInput)
	}
	patch := map[string]any{}
	if summary != "" {
		patch["summary"] = summary
	}
	if description != "" {
		patch["description"] = description
	}
	if startStr != "" {
		start, err := time.Parse(time.RFC3339, startStr)
		if err != nil {
			return calEventFull{}, fmt.Errorf("%w: start must be RFC3339", errInvalidInput)
		}
		patch["start"] = map[string]string{"dateTime": start.Format(time.RFC3339)}
	}
	if endStr != "" {
		end, err := time.Parse(time.RFC3339, endStr)
		if err != nil {
			return calEventFull{}, fmt.Errorf("%w: end must be RFC3339", errInvalidInput)
		}
		patch["end"] = map[string]string{"dateTime": end.Format(time.RFC3339)}
	}
	if len(patch) == 0 {
		return calEventFull{}, fmt.Errorf("%w: at least one field to update is required", errInvalidInput)
	}

	var updated rawEvent
	if err := s.apiPatch(ctx, eventsURL(calID)+"/"+url.PathEscape(eventID), patch, &updated); err != nil {
		return calEventFull{}, err
	}
	s.audit.LogEvent(ctx, audit.EventStateChange, "calendar event updated")
	return updated.toFull(calID), nil
}

// deleteEvent deletes an event outright — irreversible, so callers (MCP tool
// description, UI confirm) are responsible for making that clear upfront.
func (s *Service) deleteEvent(ctx context.Context, calID, eventID string) error {
	if eventID == "" {
		return fmt.Errorf("%w: eventId is required", errInvalidInput)
	}
	if err := s.apiDelete(ctx, eventsURL(calID)+"/"+url.PathEscape(eventID)); err != nil {
		return err
	}
	s.audit.LogEvent(ctx, audit.EventStateChange, "calendar event deleted")
	return nil
}

// respondEvent RSVPs to an event the caller is invited to, by finding their own
// attendee entry (Self==true) and patching its responseStatus. Google requires
// the full attendees list on a PATCH that touches attendees, so this fetches the
// event first rather than guessing at a partial update.
func (s *Service) respondEvent(ctx context.Context, calID, eventID, status string) (calEventFull, error) {
	if eventID == "" {
		return calEventFull{}, fmt.Errorf("%w: eventId is required", errInvalidInput)
	}
	switch status {
	case "accepted", "declined", "tentative":
	default:
		return calEventFull{}, fmt.Errorf("%w: status must be accepted, declined, or tentative", errInvalidInput)
	}

	var raw rawEvent
	if err := s.apiGet(ctx, eventsURL(calID)+"/"+url.PathEscape(eventID), &raw); err != nil {
		return calEventFull{}, err
	}
	found := false
	for i := range raw.Attendees {
		if raw.Attendees[i].Self {
			raw.Attendees[i].ResponseStatus = status
			found = true
			break
		}
	}
	if !found {
		return calEventFull{}, fmt.Errorf("%w: you are not an attendee on this event", errInvalidInput)
	}

	var updated rawEvent
	if err := s.apiPatch(ctx, eventsURL(calID)+"/"+url.PathEscape(eventID), map[string]any{"attendees": raw.Attendees}, &updated); err != nil {
		return calEventFull{}, err
	}
	s.audit.LogEvent(ctx, audit.EventStateChange, "calendar event response: "+status)
	return updated.toFull(calID), nil
}
