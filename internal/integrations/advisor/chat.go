package advisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"nexus/internal/claudecli"
)

// chat.go runs one advisor turn: spawn `claude -p` on the subscription, stream
// its text to the browser, record tool activity and fact chips, and persist the
// result. Memory lives in SQLite, not in the CLI session: a turn that starts a
// session (new conversation, rotated, or expired) gets the facts and summaries
// injected in front of the user's message.

const (
	rotateAfterMsgs = 20 // messages per CLI session before summarize + fresh session
	turnTimeout     = 10 * time.Minute
)

// disallowed is belt-and-braces: --tools already removes every built-in except
// (optionally) WebSearch, so the model's only reach is the advisor MCP server.
const disallowed = "Bash,Edit,Write,Read,WebFetch,Glob,Grep,NotebookEdit"

// turn is one in-flight advisor reply. MCP tool calls (another goroutine) push
// fact chips and snapshots into it via Module.notify.
type turn struct {
	conv   int64
	mu     sync.Mutex
	send   func(v any) // SSE out; safe after the client leaves (writes just fail)
	events []map[string]any
}

// record persists an event on the turn's assistant message and streams it.
func (t *turn) record(ev map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, ev)
	if ev["type"] == "snapshot" {
		t.send(map[string]any{"type": "snapshot"}) // the drawer refetches; don't stream 10KB twice
		return
	}
	t.send(ev)
}

func (t *turn) emit(v any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.send(v)
}

// notify routes an MCP-side event to the conversation's running turn, if any.
func (m *Module) notify(conv int64, ev map[string]any) {
	m.mu.Lock()
	t := m.active[conv]
	m.mu.Unlock()
	if t != nil {
		t.record(ev)
	}
}

// claim marks a conversation busy; false if a turn (or summary) already runs.
func (m *Module) claim(conv int64, t *turn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[conv] != nil {
		return false
	}
	m.active[conv] = t
	return true
}

func (m *Module) release(conv int64) {
	m.mu.Lock()
	delete(m.active, conv)
	m.mu.Unlock()
}

const checkinPrompt = `Weekly check-in. Call get_snapshot (and get_net_worth_history with days=7), then give me:
1. Net worth change this week and over 90 days.
2. Drift vs my target allocations, with exact buy/sell amounts (use calculate).
3. Progress on each goal and whether it's on track.
4. A short numbered list of action items for this week.
Save any new decisions with remember_fact.`

// runTurn executes one user message end to end. It owns the conversation
// (claimed by the caller) until it returns.
func (m *Module) runTurn(ctx context.Context, t *turn, conv int64, text string) error {
	c, err := m.store.conversation(ctx, conv)
	if err != nil {
		return err
	}
	st, err := m.store.settings(ctx)
	if err != nil {
		return err
	}

	block := ""
	if c.SessionID == "" {
		if block, err = m.memoryBlock(ctx, c, text, 0); err != nil {
			return err
		}
	}
	userID, err := m.store.addMessage(ctx, conv, Message{Role: "user", Content: text, Context: block})
	if err != nil {
		return err
	}

	model := claudecli.ModelOpus
	if until := m.opusLimitedUntil(); st.SonnetFallback && until.After(time.Now()) {
		model = claudecli.ModelSonnet
		t.record(map[string]any{"type": "limit", "model": claudecli.ModelOpus, "resetsAt": until.Unix(), "fallback": true})
	}
	res := m.runCLI(ctx, t, c.SessionID, model, withBlock(block, text), st.WebSearch)

	// A CLI session expires (Claude Code prunes old sessions); our messages
	// don't. Start fresh with injected memory instead.
	if c.SessionID != "" && res.text == "" && strings.Contains(res.errText, "No conversation found") {
		if block, err = m.memoryBlock(ctx, c, text, userID); err == nil {
			c.SessionID = ""
			_ = m.store.setContext(ctx, userID, block) // the drawer shows what was actually injected
			res = m.runCLI(ctx, t, "", model, withBlock(block, text), st.WebSearch)
		}
	}

	if res.limited && res.text == "" {
		if res.model == claudecli.ModelOpus && res.resetsAt > 0 {
			m.setOpusLimitedUntil(time.Unix(res.resetsAt, 0))
		}
		fallback := st.SonnetFallback && res.model == claudecli.ModelOpus
		t.record(map[string]any{"type": "limit", "model": res.model, "resetsAt": res.resetsAt, "fallback": fallback})
		if fallback {
			res = m.runCLI(ctx, t, c.SessionID, claudecli.ModelSonnet, withBlock(block, text), st.WebSearch)
		}
	}

	if res.text == "" {
		msg := res.errText
		switch {
		case res.limited:
			msg = "usage limit hit"
		case msg == "":
			msg = "the advisor returned no answer"
		}
		t.emit(map[string]any{"type": "error", "error": msg})
		return nil
	}

	t.mu.Lock()
	events, _ := json.Marshal(t.events)
	t.mu.Unlock()
	id, err := m.store.addMessage(ctx, conv, Message{Role: "assistant", Content: res.text, Events: events, Model: res.model})
	if err != nil {
		return err
	}
	if res.sessionID != "" {
		if err := m.store.setSession(ctx, conv, res.sessionID); err != nil {
			return err
		}
	}
	t.emit(map[string]any{"type": "done", "messageId": id, "model": res.model})

	// Long session: fold it into a summary and start fresh next turn. Runs while
	// the conversation is still claimed so a new turn can't race the rotation.
	if c, err := m.store.conversation(ctx, conv); err == nil && c.SessionMsgs >= rotateAfterMsgs {
		if err := m.summarize(ctx, conv); err != nil {
			log.Printf("advisor: summarize conversation %d: %v", conv, err)
		}
	}
	return nil
}

func withBlock(block, text string) string {
	if block == "" {
		return text
	}
	return block + "\n\n" + text
}

type cliResult struct {
	sessionID string
	model     string
	text      string
	errText   string
	limited   bool
	resetsAt  int64
}

// runCLI spawns one `claude -p` turn and streams it into t.
func (m *Module) runCLI(ctx context.Context, t *turn, resume, model, prompt string, web bool) cliResult {
	res := cliResult{model: model}
	ctx, cancel := context.WithTimeout(ctx, turnTimeout)
	defer cancel()

	builtins, allowed := "", "mcp__advisor__*"
	if web {
		builtins, allowed = "WebSearch", allowed+",WebSearch"
	}
	mcpCfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"advisor": map[string]any{"type": "http", "url": m.mcpURL(t.conv)},
	}})
	args := append(claudecli.BaseArgs(model),
		"--include-partial-messages",
		"--append-system-prompt-file", m.promptPath,
		"--mcp-config", string(mcpCfg),
		"--tools", builtins,
		"--allowedTools", allowed,
		"--disallowedTools", disallowed,
		"--permission-mode", "dontAsk",
	)
	if resume != "" {
		args = append(args, "--resume", resume)
	}
	cmd := exec.CommandContext(ctx, m.bin, args...)
	cmd.Dir = m.sandbox
	cmd.Env = claudecli.Env()
	cmd.Stdin = strings.NewReader(prompt) // -p with no prompt arg reads stdin: no argv size limit
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		res.errText = err.Error()
		return res
	}
	if err := cmd.Start(); err != nil {
		res.errText = "could not start claude: " + err.Error()
		return res
	}

	var text strings.Builder
	_ = claudecli.Stream(stdout, func(e claudecli.Event) {
		switch e.Type {
		case "system":
			if e.Subtype == "init" {
				res.sessionID = e.SessionID
				if e.Model != "" {
					res.model = e.Model
				}
			}
		case "stream_event":
			var ev struct {
				Type         string `json:"type"`
				ContentBlock struct {
					Type string `json:"type"`
					Name string `json:"name"`
				} `json:"content_block"`
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			}
			if json.Unmarshal(e.Event, &ev) != nil {
				return
			}
			switch {
			case ev.Type == "content_block_start" && ev.ContentBlock.Type == "text" && text.Len() > 0:
				text.WriteString("\n\n") // separate text before and after a tool call
				t.emit(map[string]any{"type": "delta", "text": "\n\n"})
			case ev.Type == "content_block_start" && strings.HasSuffix(ev.ContentBlock.Type, "tool_use"):
				t.record(map[string]any{"type": "tool", "name": strings.TrimPrefix(ev.ContentBlock.Name, "mcp__advisor__")})
			case ev.Type == "content_block_delta" && ev.Delta.Type == "text_delta":
				text.WriteString(ev.Delta.Text)
				t.emit(map[string]any{"type": "delta", "text": ev.Delta.Text})
			}
		case "rate_limit_event":
			m.setUsage(e.RateLimit)
			t.emit(map[string]any{"type": "usage", "usage": m.usageView()})
			if e.RateLimit.Rejected() {
				res.limited, res.resetsAt = true, e.RateLimit.ResetsAt
			}
		case "result":
			if hit, at := claudecli.LimitHit(e); hit {
				res.limited = true
				if at > 0 {
					res.resetsAt = at
				}
			} else if e.IsError {
				res.errText = e.ErrText()
			} else if text.Len() == 0 {
				text.WriteString(e.Result)
			}
		}
	})
	if err := cmd.Wait(); res.errText == "" && text.Len() == 0 && !res.limited {
		res.errText = strings.TrimSpace(lastLines(stderr.String(), 3))
		if res.errText == "" && err != nil {
			res.errText = err.Error()
		}
	}
	res.text = strings.TrimSpace(text.String())
	return res
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// --- memory injection -----------------------------------------------------------

// memoryBlock is what a fresh CLI session gets in front of the first message:
// every active fact by category, the 5 newest summaries, older summaries that
// match the question, and (for a rotated/expired session) this conversation's
// own summaries plus its unsummarized tail (messages before beforeID, when
// set, so the current question isn't echoed). It's stored on the user message
// so the context drawer shows exactly what was injected.
func (m *Module) memoryBlock(ctx context.Context, c Conversation, question string, beforeID int64) (string, error) {
	facts, err := m.store.facts(ctx, false)
	if err != nil {
		return "", err
	}
	recent, err := m.store.recentSummaries(ctx, 5)
	if err != nil {
		return "", err
	}
	older, err := m.store.matchingSummaries(ctx, question, 5, 3)
	if err != nil {
		return "", err
	}
	own, err := m.store.conversationSummaries(ctx, c.ID)
	if err != nil {
		return "", err
	}
	through, err := m.store.summarizedThrough(ctx, c.ID)
	if err != nil {
		return "", err
	}
	tail, err := m.store.messages(ctx, c.ID, through)
	if err != nil {
		return "", err
	}
	if beforeID > 0 {
		for i, msg := range tail {
			if msg.ID >= beforeID {
				tail = tail[:i]
				break
			}
		}
	}

	var b strings.Builder
	b.WriteString("<nexus_memory>\nToday is " + time.Now().Format("Monday, January 2, 2006") + ".\n")
	b.WriteString("\n## Long-term facts (ids for update_fact / forget_fact)\n")
	if len(facts) == 0 {
		b.WriteString("(none yet: save durable facts with remember_fact as you learn them)\n")
	}
	lastCat := ""
	for _, f := range facts {
		if f.Category != lastCat {
			b.WriteString("### " + f.Category + "\n")
			lastCat = f.Category
		}
		fmt.Fprintf(&b, "- [#%d] %s (%s)\n", f.ID, f.Content, day(f.UpdatedAt))
	}
	writeSummaries := func(title string, ss []Summary) {
		var kept []Summary
		for _, s := range ss {
			if s.ConversationID != c.ID {
				kept = append(kept, s)
			}
		}
		if len(kept) == 0 {
			return
		}
		b.WriteString("\n## " + title + "\n")
		for _, s := range kept {
			fmt.Fprintf(&b, "- %s, \"%s\": %s\n", day(s.CreatedAt), s.Title, s.Summary)
		}
	}
	writeSummaries("Recent conversations", recent)
	writeSummaries("Older conversations related to this question", older)
	if len(own) > 0 || len(tail) > 0 {
		b.WriteString("\n## Earlier in this conversation\n")
		for _, s := range own {
			b.WriteString(s.Summary + "\n")
		}
		if len(tail) > 10 {
			tail = tail[len(tail)-10:]
		}
		for _, msg := range tail {
			who := "Kieran"
			if msg.Role == "assistant" {
				who = "You"
			}
			fmt.Fprintf(&b, "%s: %s\n", who, clip(msg.Content, 1500))
		}
	}
	b.WriteString("</nexus_memory>")
	return b.String(), nil
}

func day(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// --- summaries -------------------------------------------------------------------

const summaryPrompt = `Summarize this conversation between Kieran and his personal financial advisor, for the advisor's long-term memory.
Under 150 words. Lead with decisions made and action items (exact dollar amounts, tickers, accounts), then open questions.
Plain text, no preamble, no em dashes.`

// summarize folds a conversation's unsummarized messages into a summary with a
// cheap Sonnet call, then rotates its CLI session if that session is long.
func (m *Module) summarize(ctx context.Context, conv int64) error {
	through, err := m.store.summarizedThrough(ctx, conv)
	if err != nil {
		return err
	}
	msgs, err := m.store.messages(ctx, conv, through)
	if err != nil || len(msgs) == 0 {
		return err
	}
	prior, err := m.store.conversationSummaries(ctx, conv)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(summaryPrompt + "\n\n")
	if len(prior) > 0 {
		b.WriteString("Summary of the conversation before this part:\n" + prior[len(prior)-1].Summary + "\n\n")
	}
	b.WriteString("Transcript:\n")
	for _, msg := range msgs {
		who := "Kieran"
		if msg.Role == "assistant" {
			who = "Advisor"
		}
		fmt.Fprintf(&b, "%s: %s\n\n", who, clip(msg.Content, 4000))
	}
	text, err := m.ask(ctx, claudecli.ModelSonnet, clip(b.String(), 60000))
	if err != nil {
		return err
	}
	if err := m.store.addSummary(ctx, conv, text, msgs[len(msgs)-1].ID); err != nil {
		return err
	}
	if c, err := m.store.conversation(ctx, conv); err == nil && c.SessionMsgs >= rotateAfterMsgs {
		return m.store.rotateSession(ctx, conv)
	}
	return nil
}

// ask runs a one-shot, tool-less prompt and returns the reply text.
func (m *Module) ask(ctx context.Context, model, prompt string) (string, error) {
	if m.bin == "" {
		return "", errors.New("claude CLI not found")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	args := append(claudecli.BaseArgs(model), "--tools", "", "--no-session-persistence")
	cmd := exec.CommandContext(ctx, m.bin, args...)
	cmd.Dir = m.sandbox
	cmd.Env = claudecli.Env()
	cmd.Stdin = strings.NewReader(prompt)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var out, errText string
	_ = claudecli.Stream(stdout, func(e claudecli.Event) {
		switch e.Type {
		case "rate_limit_event":
			m.setUsage(e.RateLimit)
		case "result":
			if e.IsError {
				errText = e.ErrText()
			} else {
				out = e.Result
			}
		}
	})
	_ = cmd.Wait()
	if out == "" {
		if errText == "" {
			errText = "no result"
		}
		return "", errors.New(errText)
	}
	return strings.TrimSpace(out), nil
}

// summarizeIdle is the scheduler job: summarize conversations idle 30+ minutes
// (or with 20+ unsummarized messages), skipping any with a turn in flight.
func (m *Module) summarizeIdle(ctx context.Context) error {
	ids, err := m.store.dueForSummary(ctx, 30, rotateAfterMsgs)
	if err != nil {
		return err
	}
	for _, id := range ids {
		t := &turn{conv: id, send: func(any) {}}
		if !m.claim(id, t) {
			continue
		}
		err := m.summarize(ctx, id)
		m.release(id)
		if err != nil {
			return fmt.Errorf("conversation %d: %w", id, err)
		}
	}
	return nil
}
