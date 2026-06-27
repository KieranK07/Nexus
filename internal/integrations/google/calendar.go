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
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": "calendar request failed"})
}

// calendarModule is the Calendar integrations.Module: a today+this-week glance
// card plus a create-event route. Events are only ever created through an
// explicit confirm action in the UI — never silently.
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

// --- full calendar view (calendar.readonly + calendar.events) ---

// handleListCalendars returns the user's calendars for the picker.
func (m *calendarModule) handleListCalendars(w http.ResponseWriter, r *http.Request) {
	var resp struct {
		Items []struct {
			ID              string `json:"id"`
			Summary         string `json:"summary"`
			BackgroundColor string `json:"backgroundColor"`
			Primary         bool   `json:"primary"`
			Selected        bool   `json:"selected"`
		} `json:"items"`
	}
	if err := m.svc.apiGet(r.Context(), calendarAPIBase+"/users/me/calendarList", &resp); err != nil {
		calendarErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calendars": resp.Items})
}

type calTime struct {
	DateTime string `json:"dateTime"`
	Date     string `json:"date"`
}

type calEventFull struct {
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	Start      string `json:"start"` // RFC3339, or YYYY-MM-DD for all-day
	End        string `json:"end"`
	AllDay     bool   `json:"allDay"`
	CalendarID string `json:"calendarId"`
}

// handleListEvents lists events on one calendar between timeMin and timeMax
// (RFC3339). Recurring events are expanded (singleEvents) and ordered by start.
func (m *calendarModule) handleListEvents(w http.ResponseWriter, r *http.Request) {
	calID := r.URL.Query().Get("calendarId")
	q := url.Values{}
	q.Set("singleEvents", "true")
	q.Set("orderBy", "startTime")
	q.Set("maxResults", fmt.Sprintf("%d", calendarRangeN))
	if v := r.URL.Query().Get("timeMin"); v != "" {
		q.Set("timeMin", v)
	}
	if v := r.URL.Query().Get("timeMax"); v != "" {
		q.Set("timeMax", v)
	}

	var resp struct {
		Items []struct {
			ID      string  `json:"id"`
			Summary string  `json:"summary"`
			Start   calTime `json:"start"`
			End     calTime `json:"end"`
		} `json:"items"`
	}
	if err := m.svc.apiGet(r.Context(), eventsURL(calID)+"?"+q.Encode(), &resp); err != nil {
		calendarErr(w, err)
		return
	}

	events := make([]calEventFull, 0, len(resp.Items))
	for _, it := range resp.Items {
		ev := calEventFull{ID: it.ID, Summary: it.Summary, CalendarID: calID}
		if ev.Summary == "" {
			ev.Summary = "(no title)"
		}
		if it.Start.Date != "" {
			ev.Start, ev.End, ev.AllDay = it.Start.Date, it.End.Date, true
		} else {
			ev.Start, ev.End = it.Start.DateTime, it.End.DateTime
		}
		events = append(events, ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// --- event creation (calendar.events) — explicit confirm in the UI ---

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
	if strings.TrimSpace(body.Summary) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "summary is required"})
		return
	}
	start, err := time.Parse(time.RFC3339, body.Start)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "start must be RFC3339 (e.g. 2026-06-15T14:00:00Z)"})
		return
	}
	end, err := time.Parse(time.RFC3339, body.End)
	if err != nil {
		// Default to a one-hour event when no end is supplied.
		end = start.Add(time.Hour)
	}

	payload := map[string]any{
		"summary":     body.Summary,
		"description": body.Description,
		"start":       map[string]string{"dateTime": start.Format(time.RFC3339)},
		"end":         map[string]string{"dateTime": end.Format(time.RFC3339)},
	}

	var created struct {
		ID string `json:"id"`
	}
	if err := m.svc.apiPostJSON(r.Context(), eventsURL(body.CalendarID), payload, &created); err != nil {
		if errors.Is(err, errNotConnected) || errors.Is(err, errReconnect) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "Google not connected"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "could not create event"})
		return
	}

	m.svc.audit.LogEvent(r.Context(), audit.EventStateChange, "calendar event created")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": created.ID})
}
