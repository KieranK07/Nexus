package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

const (
	gmailBase      = "https://gmail.googleapis.com/gmail/v1/users/me"
	gmailPreviewN  = 5  // how many unread subjects to show on the glance card
	gmailListN     = 25 // page size for the mailbox browser
	gmailDraftBody = 32 * 1024
)

type gmailHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// gmailErr maps a Google API error to an HTTP response: a not-connected/reconnect
// state is a 409 the UI turns into a "connect Google" prompt; anything else is a
// transient upstream failure (502).
func gmailErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotConnected) || errors.Is(err, errReconnect) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Google not connected"})
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": "gmail request failed"})
}

// gmailModule is the Gmail integrations.Module: an unread glance card plus a
// draft-creation route. It NEVER sends mail — gmail.compose only creates drafts.
type gmailModule struct{ svc *Service }

func (m *gmailModule) Name() string { return "gmail" }

func (m *gmailModule) Routes(r chi.Router) {
	// Behind session + CSRF (mounted in the protected group).
	r.Get("/messages", m.handleList)         // list a folder/search (readonly)
	r.Get("/messages/{id}", m.handleGet)      // full message body (readonly)
	r.Post("/drafts", m.handleCreateDraft)    // compose a draft (gmail.compose)
	r.Post("/send", m.handleSend)             // send mail (gmail.send) — explicit
}

func (m *gmailModule) Data(ctx context.Context) (any, error) {
	return m.svc.gmailCard(ctx)
}

// gmailCardData is the specialized payload the GmailCard renderer consumes.
type gmailCardData struct {
	Label    string     `json:"label"`
	Title    string     `json:"title"`
	State    connState  `json:"state"`
	Unread   int        `json:"unread"`
	Messages []gmailMsg `json:"messages,omitempty"`
	Provider string     `json:"provider"`
}

type gmailMsg struct {
	From    string `json:"from"`
	Subject string `json:"subject"`
}

func (s *Service) gmailCard(ctx context.Context) (any, error) {
	base := gmailCardData{Label: "EMAIL", Title: "Email", Provider: "google"}

	switch s.mgr.state() {
	case stateDisconnected:
		base.State = stateDisconnected
		return base, nil
	case stateReconnect:
		base.State = stateReconnect
		return base, nil
	}

	unread, msgs, err := s.fetchGmail(ctx)
	if err != nil {
		// A refresh that failed with invalid_grant flips the manager to reconnect;
		// surface that as a card state rather than a skipped card.
		if errors.Is(err, errReconnect) {
			base.State = stateReconnect
			return base, nil
		}
		// Transient (timeout/network/5xx) — let the dashboard skip+log this card.
		return nil, err
	}
	base.State = stateConnected
	base.Unread = unread
	base.Messages = msgs
	return base, nil
}

// fetchGmail returns the unread count and a few unread message previews.
func (s *Service) fetchGmail(ctx context.Context) (int, []gmailMsg, error) {
	// Exact unread count from the UNREAD label.
	var label struct {
		MessagesUnread int `json:"messagesUnread"`
	}
	if err := s.apiGet(ctx, gmailBase+"/labels/UNREAD", &label); err != nil {
		return 0, nil, err
	}

	// Most-recent unread message ids for the preview lines.
	listURL := gmailBase + "/messages?q=" + url.QueryEscape("is:unread") +
		fmt.Sprintf("&maxResults=%d", gmailPreviewN)
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := s.apiGet(ctx, listURL, &list); err != nil {
		return 0, nil, err
	}

	msgs := s.fetchMessageHeaders(ctx, idsOf(list.Messages))
	return label.MessagesUnread, msgs, nil
}

func idsOf(items []struct {
	ID string `json:"id"`
}) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

// fetchMessageHeaders pulls From/Subject for each id concurrently (bounded by
// len(ids) ≤ gmailPreviewN). Individual failures are tolerated — a glance card
// shouldn't fail because one message couldn't be read.
func (s *Service) fetchMessageHeaders(ctx context.Context, ids []string) []gmailMsg {
	out := make([]gmailMsg, len(ids))
	ok := make([]bool, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			u := gmailBase + "/messages/" + url.PathEscape(id) +
				"?format=metadata&metadataHeaders=From&metadataHeaders=Subject"
			var msg struct {
				Payload struct {
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"payload"`
			}
			if err := s.apiGet(ctx, u, &msg); err != nil {
				return
			}
			gm := gmailMsg{}
			for _, h := range msg.Payload.Headers {
				switch h.Name {
				case "From":
					gm.From = trimFrom(h.Value)
				case "Subject":
					gm.Subject = h.Value
				}
			}
			if gm.Subject == "" {
				gm.Subject = "(no subject)"
			}
			out[i] = gm
			ok[i] = true
		}(i, id)
	}
	wg.Wait()

	msgs := make([]gmailMsg, 0, len(ids))
	for i := range out {
		if ok[i] {
			msgs = append(msgs, out[i])
		}
	}
	return msgs
}

// trimFrom reduces a From header to a display name or bare address.
func trimFrom(v string) string {
	if i := strings.IndexByte(v, '<'); i > 0 {
		name := strings.TrimSpace(strings.Trim(v[:i], `"`))
		if name != "" {
			return name
		}
	}
	return strings.Trim(v, "<>")
}

// --- draft creation (gmail.compose) — NEVER sends ---

func (m *gmailModule) handleCreateDraft(w http.ResponseWriter, r *http.Request) {
	var body struct {
		To      string `json:"to"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, gmailDraftBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(body.To) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "recipient (to) is required"})
		return
	}

	raw := buildRawMessage(body.To, body.Subject, body.Body)
	payload := map[string]any{"message": map[string]any{"raw": raw}}

	var created struct {
		ID string `json:"id"`
	}
	if err := m.svc.apiPostJSON(r.Context(), gmailBase+"/drafts", payload, &created); err != nil {
		if errors.Is(err, errNotConnected) || errors.Is(err, errReconnect) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "Google not connected"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "could not create draft"})
		return
	}

	// Audit the action — never the content or any token.
	m.svc.audit.LogEvent(r.Context(), audit.EventStateChange, "gmail draft created")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": created.ID})
}

// --- mailbox browser (gmail.readonly) ---

type mailItem struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Subject string `json:"subject"`
	Date    string `json:"date"`
	Snippet string `json:"snippet"`
	Unread  bool   `json:"unread"`
}

// handleList lists messages matching q (a Gmail search; defaults to the inbox),
// newest first, with an opaque nextPageToken for "load more".
func (m *gmailModule) handleList(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = "in:inbox"
	}
	u := fmt.Sprintf("%s/messages?maxResults=%d&q=%s", gmailBase, gmailListN, url.QueryEscape(q))
	if tok := r.URL.Query().Get("pageToken"); tok != "" {
		u += "&pageToken=" + url.QueryEscape(tok)
	}
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := m.svc.apiGet(r.Context(), u, &list); err != nil {
		gmailErr(w, err)
		return
	}
	items := m.svc.fetchListItems(r.Context(), idsOf(list.Messages))
	writeJSON(w, http.StatusOK, map[string]any{"messages": items, "nextPageToken": list.NextPageToken})
}

// fetchListItems pulls From/Subject/Date + snippet + unread for each id
// concurrently (bounded by gmailListN). Order is preserved by index; failures
// are dropped rather than failing the whole list.
func (s *Service) fetchListItems(ctx context.Context, ids []string) []mailItem {
	out := make([]mailItem, len(ids))
	ok := make([]bool, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			u := gmailBase + "/messages/" + url.PathEscape(id) +
				"?format=metadata&metadataHeaders=From&metadataHeaders=Subject&metadataHeaders=Date"
			var msg struct {
				Snippet  string        `json:"snippet"`
				LabelIds []string      `json:"labelIds"`
				Payload  struct{ Headers []gmailHeader `json:"headers"` } `json:"payload"`
			}
			if err := s.apiGet(ctx, u, &msg); err != nil {
				return
			}
			it := mailItem{ID: id, Snippet: msg.Snippet, Unread: slices.Contains(msg.LabelIds, "UNREAD")}
			for _, h := range msg.Payload.Headers {
				switch h.Name {
				case "From":
					it.From = trimFrom(h.Value)
				case "Subject":
					it.Subject = h.Value
				case "Date":
					it.Date = h.Value
				}
			}
			if it.Subject == "" {
				it.Subject = "(no subject)"
			}
			out[i], ok[i] = it, true
		}(i, id)
	}
	wg.Wait()
	items := make([]mailItem, 0, len(ids))
	for i := range out {
		if ok[i] {
			items = append(items, out[i])
		}
	}
	return items
}

// gmailPart is one node of a message's MIME tree.
type gmailPart struct {
	MimeType string        `json:"mimeType"`
	Headers  []gmailHeader `json:"headers"`
	Body     struct {
		Data string `json:"data"`
	} `json:"body"`
	Parts []gmailPart `json:"parts"`
}

// handleGet returns the full message: key headers plus the plain-text and/or
// HTML body. The HTML is sanitized client-side before rendering.
func (m *gmailModule) handleGet(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	u := gmailBase + "/messages/" + url.PathEscape(id) + "?format=full"
	var msg struct {
		ID       string    `json:"id"`
		Snippet  string    `json:"snippet"`
		LabelIds []string  `json:"labelIds"`
		Payload  gmailPart `json:"payload"`
	}
	if err := m.svc.apiGet(r.Context(), u, &msg); err != nil {
		gmailErr(w, err)
		return
	}
	text, html := extractBody(msg.Payload)
	resp := map[string]any{
		"id":      msg.ID,
		"snippet": msg.Snippet,
		"body":    text,
		"html":    html,
		"unread":  slices.Contains(msg.LabelIds, "UNREAD"),
	}
	for _, h := range msg.Payload.Headers {
		switch h.Name {
		case "From", "To", "Cc", "Subject", "Date":
			resp[strings.ToLower(h.Name)] = h.Value
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// extractBody walks the MIME tree and returns the first text/plain and first
// text/html bodies it finds (either may be empty).
func extractBody(p gmailPart) (text, html string) {
	var walk func(gmailPart)
	walk = func(p gmailPart) {
		switch {
		case strings.HasPrefix(p.MimeType, "text/plain") && text == "" && p.Body.Data != "":
			text = decodeB64URL(p.Body.Data)
		case strings.HasPrefix(p.MimeType, "text/html") && html == "" && p.Body.Data != "":
			html = decodeB64URL(p.Body.Data)
		}
		for _, c := range p.Parts {
			walk(c)
		}
	}
	walk(p)
	return text, html
}

// decodeB64URL decodes Gmail's url-safe base64 body data (with or without pad).
func decodeB64URL(s string) string {
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return string(b)
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return string(b)
	}
	return ""
}

// --- send (gmail.send) — explicit user action, audited, never automatic ---

func (m *gmailModule) handleSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		To      string `json:"to"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, gmailDraftBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(body.To) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "recipient (to) is required"})
		return
	}

	payload := map[string]any{"raw": buildRawMessage(body.To, body.Subject, body.Body)}
	var sent struct {
		ID string `json:"id"`
	}
	if err := m.svc.apiPostJSON(r.Context(), gmailBase+"/messages/send", payload, &sent); err != nil {
		gmailErr(w, err)
		return
	}
	m.svc.audit.LogEvent(r.Context(), audit.EventStateChange, "gmail message sent")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": sent.ID})
}

// headerSafe strips CR and LF so a caller-supplied value can't smuggle extra
// headers into the message. The reply form pre-fills To/Subject from the raw
// headers of the message being replied to, so these strings are attacker
// controlled: without this, a crafted incoming mail can add a Bcc to itself
// that goes out under the owner's address on Reply → Send.
func headerSafe(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// buildRawMessage assembles a minimal RFC 5322 message and base64url-encodes it
// as the Gmail API expects (raw, unpadded URL-safe base64).
func buildRawMessage(to, subject, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "To: %s\r\n", headerSafe(to))
	// QEncoding also gets non-ASCII subjects onto the wire correctly; it is a
	// no-op for plain ASCII, so headerSafe still does the security work.
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", headerSafe(subject)))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
	b.WriteString("\r\n")
	b.WriteString(text)
	return base64.RawURLEncoding.EncodeToString([]byte(b.String()))
}
