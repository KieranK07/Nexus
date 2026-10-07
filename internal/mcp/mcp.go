// Package mcp exposes Nexus's integrations over a remote, streamable-HTTP MCP
// endpoint so an external agent (claude.ai, Claude Code) can query any data
// Nexus integrates — money, mail, calendar, home devices, terminal, and every
// module added later — through two generic tools that read the module registry.
// Registering a module makes it queryable automatically; there is no per-module
// MCP code. A module that wants to expose more than its dashboard card can
// implement Detailer (MCPData) and the query tool returns that instead.
//
// Auth is layered on top of the personal memory MCP server's shape:
//   - The secret token in the URL path (/mcp/<token>) gates the endpoint; the
//     Cloudflare Tunnel is the only thing that can reach the loopback port.
//   - Token issuance is gated on the same secret (the OAuth client_id must equal
//     it), so the OAuth endpoints are not an open token-minting oracle.
//   - The MCP endpoint requires a valid, signed, expiring bearer — the ones the
//     OAuth flow mints. A leaked access token is useless once it expires, and a
//     forged one fails the HMAC check.
//   - Every query is written to the append-only audit log.
//
// ponytail: it's still one secret end-to-end (path == client_id == signing seed),
// not a second factor — reaching /mcp needs the secret and a live signed token,
// both derived from NEXUS_MCP_TOKEN. Ceiling: whoever holds that secret has read
// access to everything Nexus knows. Upgrade path: a real IdP / per-client tokens
// if this ever needs to distinguish callers.
package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/integrations"
)

// token lifetimes: short-lived access (bounds a leaked token's blast radius),
// long-lived refresh (claude.ai silently renews without re-prompting the owner).
const (
	accessTTL  = 12 * time.Hour
	refreshTTL = 30 * 24 * time.Hour
)

// discord_post shells out to Rook's helper so the bot token, channel-name
// resolution, and REST call live in exactly one place (C:\Users\Kieran\Rook).
// ponytail: hardcoded box paths — Nexus already runs only on this machine, same
// as CLAUDE_BIN in rook.py. The winget `python` shim is a broken uv trampoline
// here, so point at the real interpreter.
const (
	rookPython     = `C:\Users\Kieran\AppData\Local\Programs\Python\Python312\python.exe`
	rookPostScript = `C:\Users\Kieran\Rook\rook_post.py`
)

// Detailer is an optional richer view for MCP: a module implementing it returns
// full detail (e.g. every named account and holding) instead of its dashboard
// card. Purely additive — modules that don't implement it fall back to Data.
type Detailer interface {
	MCPData(ctx context.Context) (any, error)
}

// Calendar is the read-only calendar surface exposed as dedicated MCP tools
// (calendar_*, below), unlike the generic list_sources/query pair — these need
// typed args (event id, time range, ...) that don't fit the generic module
// Data() shape. Implemented by *google.Service; nil when Google isn't
// configured, in which case the calendar_* tools aren't advertised.
//
// Deliberately read-only: the interface is the choke point, so a write tool
// can't be re-added to this endpoint without also widening this contract.
type Calendar interface {
	ListCalendars(ctx context.Context) (any, error)
	ListEvents(ctx context.Context, calID, timeMin, timeMax, query string) (any, error)
	GetEvent(ctx context.Context, calID, eventID string) (any, error)
	FreeBusy(ctx context.Context, calIDs []string, timeMin, timeMax string) (any, error)
}

// Handler serves the MCP endpoint and its OAuth shim.
type Handler struct {
	origin  string // public origin, e.g. https://dash.example.com (OAuth metadata)
	token   string // secret URL-path segment + OAuth client_id; the gate
	signKey []byte // HMAC key for bearer tokens, derived from token
	reg     *integrations.Registry
	audit   *audit.Logger
	cal     Calendar // nil when Google isn't configured

	mu        sync.Mutex
	authCodes map[string]authCode // OAuth authorization codes, evicted on expiry
}

type authCode struct {
	challenge string
	expiry    time.Time
}

// New builds an MCP handler bound to the given public origin, secret path token,
// module registry, and audit logger (auditor may be nil). cal may be nil (Google
// not configured), in which case the calendar_* tools are omitted.
func New(origin, token string, reg *integrations.Registry, auditor *audit.Logger, cal Calendar) *Handler {
	sum := sha256.Sum256(append([]byte("nexus-mcp-sign\x00"), token...))
	return &Handler{
		origin:    strings.TrimRight(origin, "/"),
		token:     token,
		signKey:   sum[:],
		reg:       reg,
		audit:     auditor,
		cal:       cal,
		authCodes: map[string]authCode{},
	}
}

// Mount attaches the MCP endpoint and OAuth shim to the router at the root. These
// routes are public: claude.ai reaches them server-to-server from Anthropic's
// cloud, so no session cookie is sent — the secret token is the gate.
func (h *Handler) Mount(r chi.Router) {
	r.Handle("/mcp/{token}", http.HandlerFunc(h.serveMCP))

	// OAuth 2.1 discovery + endpoints claude.ai's connector requires. Discovery is
	// advertised to remote callers only: a local client (Claude Code on loopback)
	// is exempt from auth, so it must not see OAuth metadata — otherwise it probes
	// discovery, gets the tunnel-origin resource, and fails RFC 9728 resource
	// validation against its 127.0.0.1 URL. 404 there tells it "no auth", so it
	// connects straight through.
	r.Get("/.well-known/oauth-authorization-server", remoteOnly(h.authServerMeta))
	r.Get("/.well-known/openid-configuration", remoteOnly(h.authServerMeta))
	r.Get("/.well-known/oauth-protected-resource", remoteOnly(h.protectedResourceMeta))
	r.Get("/.well-known/oauth-protected-resource/*", remoteOnly(h.protectedResourceMeta))
	r.Handle("/register", http.HandlerFunc(h.register))
	r.Get("/authorize", h.authorize)
	r.Handle("/token", http.HandlerFunc(h.oauthToken))
}

// --- MCP (JSON-RPC 2.0 over streamable HTTP, stateless) ---------------------

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // absent for notifications
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (h *Handler) serveMCP(w http.ResponseWriter, r *http.Request) {
	// Gate 1: constant-time path-token check; a mismatch is indistinguishable
	// from a nonexistent route.
	if subtle.ConstantTimeCompare([]byte(chi.URLParam(r, "token")), []byte(h.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	// Gate 2: remote callers (via the Cloudflare Tunnel) need a valid, unexpired,
	// signed bearer minted by our OAuth flow. Local callers are exempt: the server
	// binds loopback only, so a request without CF-Connecting-IP originated on this
	// box — where the secret path (and .env) is already reachable — and can skip
	// the OAuth dance. The tunnel always sets CF-Connecting-IP and a remote client
	// can't strip it (loopback is unreachable except through the tunnel), so its
	// absence reliably means local. A 401 with the resource-metadata hint is what
	// triggers a remote client's OAuth handshake.
	if r.Header.Get("CF-Connecting-IP") != "" {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !h.verifyToken(bearer, "access") {
			w.Header().Set("WWW-Authenticate",
				`Bearer resource_metadata="`+h.origin+`/.well-known/oauth-protected-resource"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	if r.Method != http.MethodPost {
		// We never push server-initiated messages, so there is no GET SSE stream.
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req rpcReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPC(w, r, rpcResp{JSONRPC: "2.0", Error: &rpcErr{-32700, "parse error"}})
		return
	}
	// Notifications (no id, e.g. notifications/initialized) get a bare ack.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := rpcResp{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = h.initialize(req.Params)
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": h.toolsList()}
	case "tools/call":
		resp.Result = h.toolsCall(r.Context(), req.Params, clientIP(r))
	default:
		resp.Error = &rpcErr{-32601, "method not found: " + req.Method}
	}
	writeRPC(w, r, resp)
}

func (h *Handler) initialize(params json.RawMessage) any { return initResult(params, "nexus") }

// initResult is the initialize reply for a tools-only server named name.
func initResult(params json.RawMessage, name string) any {
	// Echo the client's protocol version when it offers one.
	ver := "2024-11-05"
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(params, &p) == nil && p.ProtocolVersion != "" {
		ver = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": name, "version": "1"},
	}
}

// Tool is one tool for ServeTools. Call's result is returned as text when it is
// a string and pretty JSON otherwise; an error becomes an isError tool result
// the model can read and recover from.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any
	Call        func(ctx context.Context, args json.RawMessage) (any, error)
}

// ServeTools answers one MCP JSON-RPC request (streamable HTTP, stateless) over
// a fixed tool set. It does no auth: the caller gates the route first. Used by
// the advisor's loopback endpoint, which has its own tools and its own gate.
func ServeTools(w http.ResponseWriter, r *http.Request, name string, tools []Tool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req rpcReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeRPC(w, r, rpcResp{JSONRPC: "2.0", Error: &rpcErr{-32700, "parse error"}})
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := rpcResp{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = initResult(req.Params, name)
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		list := make([]any, 0, len(tools))
		for _, t := range tools {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Result = errResult("bad arguments: " + err.Error())
			break
		}
		resp.Result = errResult("unknown tool: " + p.Name)
		for _, t := range tools {
			if t.Name != p.Name {
				continue
			}
			if len(p.Arguments) == 0 {
				p.Arguments = json.RawMessage("{}")
			}
			out, err := t.Call(r.Context(), p.Arguments)
			if s, ok := out.(string); ok && err == nil {
				resp.Result = textResult(s)
			} else {
				resp.Result = jsonResult(out, err)
			}
		}
	default:
		resp.Error = &rpcErr{-32601, "method not found: " + req.Method}
	}
	writeRPC(w, r, resp)
}

// baseTools are always advertised: list_sources/query are generic over the
// registry (new modules need no MCP changes), discord_post is a one-off action
// tool in the same spirit as the calendar_* tools below.
var baseTools = []any{
	map[string]any{
		"name":        "list_sources",
		"description": "List every data source Nexus integrates (money, email, calendar, home devices, terminal, and more). Returns source names to pass to `query`.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	},
	map[string]any{
		"name":        "query",
		"description": "Return the full current data for one Nexus source. Call list_sources first for valid names. For `networth` this includes every linked bank/brokerage account by name (e.g. a Roth IRA), each holding, and manual balances — so specific questions like an individual account's balance can be answered.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"source": map[string]any{"type": "string", "description": "source name from list_sources"},
			},
			"required": []string{"source"},
		},
	},
	map[string]any{
		"name":        "discord_post",
		"description": "Post a message to Discord as Rook (Kieran's Discord agent). Sends text into any channel Rook can see, in any server Rook is in. `channel` is a channel name (e.g. general) or a numeric channel id; a name is resolved across every server Rook is a member of, and an ambiguous name returns the candidate ids to disambiguate with.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"channel": map[string]any{"type": "string", "description": "channel name or numeric channel id"},
				"message": map[string]any{"type": "string", "description": "the text to post"},
			},
			"required": []string{"channel", "message"},
		},
	},
}

// calendarTools are only advertised when h.cal != nil (Google configured).
// calendarId is optional everywhere (defaults to the primary calendar); times
// are RFC3339. Unlike query(source="calendar")'s dashboard-card summary, these
// give an agent the full read/write surface: get/list/search/freebusy plus
// create/update/delete/RSVP.
var calendarTools = []any{
	map[string]any{
		"name":        "calendar_list_calendars",
		"description": "List the user's Google calendars (id, name, whether it's primary/selected). Calendar ids from here can be passed as calendarId to the other calendar_* tools.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	},
	map[string]any{
		"name":        "calendar_list_events",
		"description": "List events on a calendar within a time range, soonest first. timeMin/timeMax are RFC3339; both default to now onward if omitted.",
		"inputSchema": objSchema(map[string]any{
			"calendarId": strProp("calendar id from calendar_list_calendars (default: primary)"),
			"timeMin":    strProp("RFC3339 lower bound, e.g. 2026-08-17T00:00:00Z (default: now)"),
			"timeMax":    strProp("RFC3339 upper bound (default: unbounded)"),
		}, nil),
	},
	map[string]any{
		"name":        "calendar_get_event",
		"description": "Get full details (attendees, description, location, link) of a single event by id.",
		"inputSchema": objSchema(map[string]any{
			"calendarId": strProp("calendar id (default: primary)"),
			"eventId":    strProp("event id, from calendar_list_events/calendar_search_events"),
		}, []string{"eventId"}),
	},
	map[string]any{
		"name":        "calendar_search_events",
		"description": "Full-text search events on a calendar (matches summary, description, location, attendees).",
		"inputSchema": objSchema(map[string]any{
			"calendarId": strProp("calendar id (default: primary)"),
			"query":      strProp("free-text search"),
			"timeMin":    strProp("RFC3339 lower bound (default: unbounded)"),
			"timeMax":    strProp("RFC3339 upper bound (default: unbounded)"),
		}, []string{"query"}),
	},
	map[string]any{
		"name":        "calendar_freebusy",
		"description": "Check busy time ranges across one or more calendars in a window — use to find free time before proposing a meeting.",
		"inputSchema": objSchema(map[string]any{
			"calendarIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "calendar ids to check (default: [\"primary\"])"},
			"timeMin":     strProp("RFC3339 lower bound"),
			"timeMax":     strProp("RFC3339 upper bound"),
		}, []string{"timeMin", "timeMax"}),
	},
	// Read-only by design. Event create/update/delete/respond tools were removed:
	// this endpoint is reachable at /mcp/<token> with a single token that doesn't
	// distinguish read from write, and loopback callers skip the bearer entirely,
	// so a write tool here is an unattended agent writing to the real calendar.
	// CLAUDE.md: Claude may *propose* events; creating one needs a UI confirm.
	// Don't re-add these without a pending-approval queue in the UI.
}

// toolsList returns the tools this handler advertises: baseTools always, plus
// calendarTools when a Calendar implementation is wired in.
func (h *Handler) toolsList() []any {
	if h.cal == nil {
		return baseTools
	}
	all := make([]any, 0, len(baseTools)+len(calendarTools))
	all = append(all, baseTools...)
	all = append(all, calendarTools...)
	return all
}

// strProp/objSchema are tiny JSON-Schema builders to keep the tool defs above
// readable instead of nested map[string]any literals everywhere.
func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func objSchema(props map[string]any, required []string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func (h *Handler) toolsCall(ctx context.Context, params json.RawMessage, ip string) any {
	var p struct {
		Name      string `json:"name"`
		Arguments struct {
			Source      string   `json:"source"`
			Channel     string   `json:"channel"`
			Message     string   `json:"message"`
			CalendarID  string   `json:"calendarId"`
			CalendarIDs []string `json:"calendarIds"`
			EventID     string   `json:"eventId"`
			Summary     string   `json:"summary"`
			Description string   `json:"description"`
			Start       string   `json:"start"`
			End         string   `json:"end"`
			Query       string   `json:"query"`
			TimeMin     string   `json:"timeMin"`
			TimeMax     string   `json:"timeMax"`
			Status      string   `json:"status"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return errResult("bad arguments: " + err.Error())
	}

	if strings.HasPrefix(p.Name, "calendar_") {
		if h.cal == nil {
			return errResult("calendar not configured")
		}
		h.logAccess(ctx, ip, p.Name)
		a := p.Arguments
		switch p.Name {
		case "calendar_list_calendars":
			return jsonResult(h.cal.ListCalendars(ctx))
		case "calendar_list_events":
			timeMin := a.TimeMin
			if timeMin == "" {
				timeMin = time.Now().Format(time.RFC3339)
			}
			return jsonResult(h.cal.ListEvents(ctx, a.CalendarID, timeMin, a.TimeMax, ""))
		case "calendar_get_event":
			return jsonResult(h.cal.GetEvent(ctx, a.CalendarID, a.EventID))
		case "calendar_search_events":
			return jsonResult(h.cal.ListEvents(ctx, a.CalendarID, a.TimeMin, a.TimeMax, a.Query))
		case "calendar_freebusy":
			return jsonResult(h.cal.FreeBusy(ctx, a.CalendarIDs, a.TimeMin, a.TimeMax))
		}
	}

	switch p.Name {
	case "list_sources":
		h.logAccess(ctx, ip, "list_sources")
		names := make([]string, 0)
		for _, m := range h.reg.Modules() {
			names = append(names, m.Name())
		}
		return textResult(strings.Join(names, "\n"))
	case "query":
		h.logAccess(ctx, ip, "query:"+p.Arguments.Source)
		m, ok := h.reg.Get(p.Arguments.Source)
		if !ok {
			return errResult("unknown source: " + p.Arguments.Source)
		}
		// Prefer the richer MCP detail view when the module offers one.
		data, err := moduleData(ctx, m)
		if err != nil {
			return errResult(err.Error())
		}
		b, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return errResult("encoding " + p.Arguments.Source + " data: " + err.Error())
		}
		return textResult(string(b))
	case "discord_post":
		if p.Arguments.Channel == "" || p.Arguments.Message == "" {
			return errResult("discord_post needs both channel and message")
		}
		h.logAccess(ctx, ip, "discord_post:"+p.Arguments.Channel)
		// Reuse Rook's helper (holds the bot token + name resolution). No shell, so
		// the message is a single argv entry — nothing to inject.
		out, err := exec.CommandContext(ctx, rookPython, rookPostScript,
			p.Arguments.Channel, p.Arguments.Message).CombinedOutput()
		if err != nil {
			return errResult("post failed: " + strings.TrimSpace(string(out)))
		}
		return textResult(strings.TrimSpace(string(out)))
	default:
		return errResult("unknown tool: " + p.Name)
	}
}

func moduleData(ctx context.Context, m integrations.Module) (any, error) {
	if d, ok := m.(Detailer); ok {
		return d.MCPData(ctx)
	}
	return m.Data(ctx)
}

func (h *Handler) logAccess(ctx context.Context, ip, detail string) {
	if h.audit == nil {
		return
	}
	h.audit.Log(ctx, audit.Entry{Event: "mcp.query", Actor: "mcp", Detail: detail, IP: ip})
}

func textResult(s string) any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}}
}

// jsonResult encodes a (data, err) pair from a Calendar call as an MCP tool
// result: the error text on failure, else the data JSON-marshaled and pretty
// printed (matches the `query` tool's existing convention below).
func jsonResult(data any, err error) any {
	if err != nil {
		return errResult(err.Error())
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return errResult("encoding result: " + err.Error())
	}
	return textResult(string(b))
}

func errResult(s string) any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}, "isError": true}
}

// writeRPC replies as SSE when the client accepts it (claude.ai does), else JSON.
func writeRPC(w http.ResponseWriter, r *http.Request, resp rpcResp) {
	body, _ := json.Marshal(resp)
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte("event: message\ndata: "))
		_, _ = w.Write(body)
		_, _ = w.Write([]byte("\n\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// clientIP prefers CF-Connecting-IP (only the Cloudflare Tunnel can set it) for
// the audit trail, falling back to the TCP peer.
func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	return r.RemoteAddr
}

// --- bearer tokens (HMAC-signed, stateless, expiring) -----------------------

// signToken mints "<payload>.<sig>" where payload is base64url JSON {typ,exp}.
func (h *Handler) signToken(typ string, ttl time.Duration) string {
	payload := fmt.Sprintf(`{"typ":%q,"exp":%d}`, typ, time.Now().Add(ttl).Unix())
	p := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return p + "." + h.sign(p)
}

// verifyToken checks the signature, type, and expiry in constant time.
func (h *Handler) verifyToken(tok, wantTyp string) bool {
	p, sig, ok := strings.Cut(tok, ".")
	if !ok {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(sig), []byte(h.sign(p))) != 1 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return false
	}
	var c struct {
		Typ string `json:"typ"`
		Exp int64  `json:"exp"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return false
	}
	return c.Typ == wantTyp && time.Now().Unix() < c.Exp
}

func (h *Handler) sign(p string) string {
	mac := hmac.New(sha256.New, h.signKey)
	mac.Write([]byte(p))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// --- OAuth shim -------------------------------------------------------------
// claude.ai's connector demands an OAuth 2.1 handshake (discovery + PKCE) before
// it speaks MCP. Unlike the mem server, the tokens minted here ARE verified on
// the MCP endpoint, and /authorize is gated on the secret (client_id) so the flow
// isn't an open token oracle. Set the connector's OAuth Client ID to the same
// value as NEXUS_MCP_TOKEN.

var corsHeaders = map[string]string{
	"Access-Control-Allow-Origin":  "*",
	"Access-Control-Allow-Headers": "*",
	"Access-Control-Allow-Methods": "*",
}

// remoteOnly serves next only for tunnel traffic (CF-Connecting-IP set); local
// loopback callers get a 404, since they authenticate via the secret path, not
// OAuth. Keeps Claude Code from attempting an OAuth handshake it doesn't need.
func remoteOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Connecting-IP") == "" {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	for k, v := range corsHeaders {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (h *Handler) authServerMeta(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                h.origin,
		"authorization_endpoint":                h.origin + "/authorize",
		"token_endpoint":                        h.origin + "/token",
		"registration_endpoint":                 h.origin + "/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"mcp"},
	})
}

func (h *Handler) protectedResourceMeta(w http.ResponseWriter, r *http.Request) {
	// RFC 9728: echo back only the resource the caller already knew; never leak
	// the secret path beyond what was in the request.
	resource := h.origin
	if rest := chi.URLParam(r, "*"); rest != "" {
		resource = h.origin + "/" + rest
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 resource,
		"authorization_servers":    []string{h.origin},
		"scopes_supported":         []string{"mcp"},
		"bearer_methods_supported": []string{"header"},
	})
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeCORSPreflight(w)
		return
	}
	var body struct {
		RedirectURIs []string `json:"redirect_uris"`
		GrantTypes   []string `json:"grant_types"`
		ResponseType []string `json:"response_types"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.GrantTypes == nil {
		body.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if body.ResponseType == nil {
		body.ResponseType = []string{"code"}
	}
	// Hand back the secret as the client_id so a client that does Dynamic Client
	// Registration (instead of using the pre-filled id) still passes /authorize's
	// client_id gate. Knowing the secret is the whole point; echoing it here does
	// not widen access.
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  h.token,
		"redirect_uris":              body.RedirectURIs,
		"grant_types":                body.GrantTypes,
		"response_types":             body.ResponseType,
		"token_endpoint_auth_method": "none",
		"client_id_issued_at":        time.Now().Unix(),
	})
}

func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// Gate token issuance on the secret: the client_id must equal NEXUS_MCP_TOKEN.
	if subtle.ConstantTimeCompare([]byte(q.Get("client_id")), []byte(h.token)) != 1 {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized_client"})
		return
	}
	redirectURI := q.Get("redirect_uri")
	if redirectURI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	code := randToken(24)
	h.mu.Lock()
	now := time.Now()
	for k, v := range h.authCodes { // evict expired so the map can't grow unbounded
		if v.expiry.Before(now) {
			delete(h.authCodes, k)
		}
	}
	h.authCodes[code] = authCode{challenge: q.Get("code_challenge"), expiry: now.Add(10 * time.Minute)}
	h.mu.Unlock()

	sep := "?"
	if strings.Contains(redirectURI, "?") {
		sep = "&"
	}
	loc := redirectURI + sep + "code=" + url.QueryEscape(code)
	if s := q.Get("state"); s != "" {
		loc += "&state=" + url.QueryEscape(s)
	}
	http.Redirect(w, r, loc, http.StatusFound)
}

func (h *Handler) oauthToken(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeCORSPreflight(w)
		return
	}
	_ = r.ParseForm()
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		h.mu.Lock()
		entry, ok := h.authCodes[r.PostForm.Get("code")]
		delete(h.authCodes, r.PostForm.Get("code"))
		h.mu.Unlock()
		if !ok || entry.expiry.Before(time.Now()) || !pkceOK(r.PostForm.Get("code_verifier"), entry.challenge) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
	case "refresh_token":
		if !h.verifyToken(r.PostForm.Get("refresh_token"), "refresh") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  h.signToken("access", accessTTL),
		"token_type":    "Bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"refresh_token": h.signToken("refresh", refreshTTL),
		"scope":         "mcp",
	})
}

// pkceOK verifies an RFC 7636 S256 challenge; an empty challenge means the client
// chose not to use PKCE.
func pkceOK(verifier, challenge string) bool {
	if challenge == "" {
		return true
	}
	sum := sha256.Sum256([]byte(verifier))
	calc := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(calc), []byte(challenge)) == 1
}

func writeCORSPreflight(w http.ResponseWriter) {
	for k, v := range corsHeaders {
		w.Header().Set(k, v)
	}
	w.WriteHeader(http.StatusNoContent)
}

func randToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is catastrophic; better to fail the handshake than
		// mint a predictable token.
		panic("mcp: rand: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
