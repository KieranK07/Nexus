// Package claude is a minimal, dependency-free client for the Anthropic Messages
// API (hand-rolled HTTP, matching internal/integrations/google rather than
// pulling in the SDK). It calls the API directly with ANTHROPIC_API_KEY — never
// the Claude subscription / Claude Code auth — and keeps Claude on rails: it
// only ever returns generated text for the caller to act on.
//
// Privacy: the API key lives only here (server-side) and is never returned to
// the frontend or written to the audit log. Audit entries record the event,
// model, and token counts — never prompt or response content.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"nexus/internal/audit"
)

// Model identifiers, kept as constants so they are trivial to bump. The default
// is the cheap/fast model; routing escalates to the stronger model for hard or
// long inputs (see route.go).
const (
	ModelDefault  = "claude-haiku-4-5"  // fast, cheap — the default
	ModelEscalate = "claude-sonnet-4-6" // stronger — for hard/long questions
)

const (
	apiVersion     = "2023-06-01"
	defaultTimeout = 30 * time.Second
)

// apiURL is the Messages API endpoint. It is a var so tests can point it at a
// mock server.
var apiURL = "https://api.anthropic.com/v1/messages"

// ErrUnavailable is returned when no API key is configured. Callers degrade
// gracefully (a clear "Claude unavailable" state) rather than crashing.
var ErrUnavailable = errors.New("claude: ANTHROPIC_API_KEY not configured")

// Client talks to the Anthropic Messages API.
type Client struct {
	apiKey string
	http   *http.Client
	audit  *audit.Logger
}

// New builds a client. An empty apiKey yields a client whose Available() is
// false; its Complete returns ErrUnavailable rather than calling out.
func New(apiKey string, auditor *audit.Logger) *Client {
	return &Client{
		apiKey: strings.TrimSpace(apiKey),
		http:   &http.Client{}, // per-request deadlines come from the context
		audit:  auditor,
	}
}

// Available reports whether an API key is configured.
func (c *Client) Available() bool { return c.apiKey != "" }

// Message is one turn in the conversation.
type Message struct {
	Role    string // "user" | "assistant"
	Content string
}

// Request is a single completion request.
type Request struct {
	System    string
	Messages  []Message
	Model     string // defaults to ModelDefault when empty
	MaxTokens int    // defaults to 1024 when <= 0
}

// Result is the text completion plus metadata (no content is logged).
type Result struct {
	Text         string
	Model        string
	InputTokens  int
	OutputTokens int
	StopReason   string
}

// Complete performs one non-streaming Messages API call. The context bounds the
// call; a missing key, network error, refusal, or API error all surface as
// errors so callers can skip+log without hanging or blanking the UI.
func (c *Client) Complete(ctx context.Context, req Request) (Result, error) {
	if !c.Available() {
		return Result{}, ErrUnavailable
	}
	model := req.Model
	if model == "" {
		model = ModelDefault
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}

	msgs := make([]apiMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, apiMessage{Role: m.Role, Content: m.Content})
	}
	body, err := json.Marshal(apiRequest{
		Model:     model,
		MaxTokens: maxTokens,
		System:    req.System,
		Messages:  msgs,
	})
	if err != nil {
		return Result{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	httpReq.Header.Set("x-api-key", c.apiKey)
	httpReq.Header.Set("anthropic-version", apiVersion)
	httpReq.Header.Set("content-type", "application/json")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		// The error body may echo request text; it goes to the server log via the
		// caller's skip+log path, never to the audit trail.
		return Result{}, fmt.Errorf("claude api %s: %s", resp.Status, strings.TrimSpace(string(snippet)))
	}

	var out apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Result{}, err
	}

	res := Result{
		Model:        out.Model,
		InputTokens:  out.Usage.InputTokens,
		OutputTokens: out.Usage.OutputTokens,
		StopReason:   out.StopReason,
	}
	res.Text = out.text()

	// Audit the call: event + model + token counts only. Never the content.
	c.audit.LogEvent(ctx, audit.EventClaudeCall,
		fmt.Sprintf("model=%s in=%d out=%d stop=%s", res.Model, res.InputTokens, res.OutputTokens, res.StopReason))

	// A safety refusal returns 200 with an empty/partial body — surface it as an
	// error so the UI shows a clear state rather than blank text.
	if res.StopReason == "refusal" {
		return res, errors.New("claude declined to answer this request")
	}
	return res, nil
}

// --- wire types ---

type apiRequest struct {
	Model     string       `json:"model"`
	MaxTokens int          `json:"max_tokens"`
	System    string       `json:"system,omitempty"`
	Messages  []apiMessage `json:"messages"`
}

type apiMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type apiResponse struct {
	Model      string `json:"model"`
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// text concatenates all text blocks in the response.
func (r apiResponse) text() string {
	var b strings.Builder
	for _, blk := range r.Content {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return strings.TrimSpace(b.String())
}
