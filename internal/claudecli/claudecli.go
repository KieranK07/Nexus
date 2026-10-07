// Package claudecli runs the Claude Code CLI headless (`claude -p`) on the
// owner's Pro/Max subscription and parses its stream-json output. Shared by the
// CONSOLE terminal and the ADVISOR tab.
//
// Billing: the CLI bills the subscription login unless the environment hands it
// an API credential, so Env strips those. SelfTest proves it at boot: the
// stream-json init event reports apiKeySource "none" for a subscription login,
// and only subscription logins get rate_limit_event usage windows (five_hour,
// seven_day). Verified on CLI 2.1.292.
//
// Isolation: --setting-sources "" keeps the owner's own hooks, plugins, and
// settings out of the child session, and --strict-mcp-config ignores their MCP
// servers. NOT --safe-mode (it also drops --mcp-config servers) and NOT --bare
// (it forces API-key auth).
package claudecli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Models. Full ids, not aliases, so a CLI alias bump can't silently change
// which model (and which usage pool) a turn draws from.
const (
	ModelOpus   = "claude-opus-5-5"
	ModelSonnet = "claude-sonnet-5-5"
	ModelHaiku  = "claude-haiku-4-5"
)

// billingVars switch the CLI from the subscription login to API billing.
var billingVars = []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN="}

// Env returns the server environment minus ANTHROPIC_API_KEY and
// ANTHROPIC_AUTH_TOKEN. CLAUDE_CODE_OAUTH_TOKEN (a subscription token) and the
// logged-in ~/.claude session are left intact.
func Env() []string {
	src := os.Environ()
	out := make([]string, 0, len(src))
next:
	for _, kv := range src {
		for _, p := range billingVars {
			if strings.HasPrefix(kv, p) {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// BaseArgs are the flags every headless, isolated stream-json run shares.
func BaseArgs(model string) []string {
	return []string{
		"-p",
		"--model", model,
		"--output-format", "stream-json",
		"--verbose",
		"--strict-mcp-config",
		"--setting-sources", "",
	}
}

// Event is one line of `--output-format stream-json`, reduced to what Nexus reads.
type Event struct {
	Type         string          `json:"type"`    // system | assistant | user | stream_event | rate_limit_event | result
	Subtype      string          `json:"subtype"` // init (system), success / error_* (result)
	SessionID    string          `json:"session_id"`
	Model        string          `json:"model"`
	APIKeySource string          `json:"apiKeySource"`
	Version      string          `json:"claude_code_version"`
	Message      json.RawMessage `json:"message"` // assistant / user turn
	Event        json.RawMessage `json:"event"`   // stream_event: raw Messages API event
	RateLimit    *RateLimit      `json:"rate_limit_info"`
	Result       string          `json:"result"`
	IsError      bool            `json:"is_error"`
	Errors       []string        `json:"errors"` // error_during_execution puts its reason here, not in result
}

// ErrText is a failed result's reason, wherever this CLI version put it.
func (e Event) ErrText() string {
	if e.Result != "" {
		return e.Result
	}
	return strings.Join(e.Errors, "; ")
}

// RateLimit is the subscription usage state reported on every turn.
type RateLimit struct {
	Status         string            `json:"status"` // allowed | allowed_warning | rejected
	ResetsAt       int64             `json:"resetsAt"`
	RateLimitType  string            `json:"rateLimitType"` // five_hour | seven_day | seven_day_opus | ...
	IsUsingOverage bool              `json:"isUsingOverage"`
	Windows        map[string]Window `json:"unifiedWindows"`
}

// Window is one usage window: utilization 0..1 and its reset (unix seconds).
type Window struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    int64   `json:"resetsAt"`
}

// Rejected reports whether this turn was refused for usage limits.
func (r *RateLimit) Rejected() bool { return r != nil && r.Status == "rejected" }

// limitText matches the CLI's usage-limit error results across versions
// ("Claude AI usage limit reached|1791396000", "You've hit your limit · resets 3pm").
var limitText = regexp.MustCompile(`(?i)usage limit|hit your limit|rate limit`)

// LimitHit reports whether a result event is a usage-limit refusal, and the
// reset time when the text carries one ("...|<unix>").
func LimitHit(e Event) (bool, int64) {
	if e.Type != "result" || !e.IsError || !limitText.MatchString(e.Result) {
		return false, 0
	}
	if i := strings.LastIndexByte(e.Result, '|'); i >= 0 {
		if ts, err := strconv.ParseInt(strings.TrimSpace(e.Result[i+1:]), 10, 64); err == nil {
			return true, ts
		}
	}
	return true, 0
}

// Stream reads newline-delimited stream-json from r, calling fn per event.
// Unparseable lines are skipped. Lines are read unbounded (tool results can be
// large), not with a line-capped Scanner.
func Stream(r io.Reader, fn func(Event)) error {
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 1 {
			var e Event
			if json.Unmarshal(line, &e) == nil {
				fn(e)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Billing is the self-test verdict shown on the ADVISOR tab.
type Billing struct {
	Checked      bool   `json:"checked"`
	OK           bool   `json:"ok"` // subscription login confirmed
	APIKeySource string `json:"apiKeySource"`
	Version      string `json:"version"`
	Detail       string `json:"detail"`
	CheckedAt    string `json:"checkedAt"`
}

// Verdict judges a self-test run's events. OK needs both signals: init's
// apiKeySource is "none" (no API credential in play) and the turn reported
// subscription usage windows.
func Verdict(events []Event) Billing {
	b := Billing{Checked: true, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	var sawInit, sawWindows bool
	var result *Event
	for i, e := range events {
		switch {
		case e.Type == "system" && e.Subtype == "init":
			sawInit = true
			b.APIKeySource, b.Version = e.APIKeySource, e.Version
		case e.Type == "rate_limit_event" && e.RateLimit != nil && len(e.RateLimit.Windows) > 0:
			sawWindows = true
		case e.Type == "result":
			result = &events[i]
		}
	}
	switch {
	case !sawInit:
		b.Detail = "the CLI produced no init event"
	case b.APIKeySource != "none":
		b.Detail = "the CLI is using an API credential (apiKeySource=" + b.APIKeySource + "), so it would bill per token, not your subscription"
	case result != nil && result.IsError && !sawWindows:
		b.Detail = "self-test failed: " + result.ErrText()
	case !sawWindows:
		b.Detail = "no subscription usage windows were reported, so subscription billing is unconfirmed"
	default:
		b.OK = true
		b.Detail = "subscription login confirmed (apiKeySource=none, usage windows reported)"
	}
	return b
}

// SelfTest runs one tiny Haiku prompt in dir and judges how it billed. It also
// returns the usage windows the run reported (nil if none).
func SelfTest(ctx context.Context, bin, dir string) (Billing, *RateLimit) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	args := append(BaseArgs(ModelHaiku), "--tools", "", "--no-session-persistence", "Reply with just: ok")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = Env()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Billing{Checked: true, Detail: err.Error()}, nil
	}
	if err := cmd.Start(); err != nil {
		return Billing{Checked: true, Detail: "could not start claude: " + err.Error()}, nil
	}
	var events []Event
	var rl *RateLimit
	_ = Stream(stdout, func(e Event) {
		events = append(events, e)
		if e.RateLimit != nil {
			rl = e.RateLimit
		}
	})
	if err := cmd.Wait(); err != nil && len(events) == 0 {
		return Billing{Checked: true, Detail: fmt.Sprintf("claude exited: %v", err)}, nil
	}
	return Verdict(events), rl
}

// Bin locates the claude binary on PATH.
func Bin() (string, error) {
	p, err := exec.LookPath("claude")
	if err != nil {
		return "", errors.New("the `claude` CLI was not found on PATH")
	}
	return p, nil
}
