// Package terminal exposes the interactive Claude Code CLI in the browser.
//
// Each browser tab opens one WebSocket, which spawns one real `claude` process
// inside a pseudo-terminal (ConPTY on Windows, a Unix PTY elsewhere) with its
// working directory set to an owner-chosen folder. The PTY is streamed verbatim
// in both directions, so the native interactive TUI — context %, the /model and
// /status readouts, usage — renders in xterm.js without Nexus reimplementing any
// of it. This is deliberately NOT `claude -p`/headless and never touches the
// Anthropic API: interactive sessions bill against the Pro/Max subscription.
//
// The PTY lifecycle is bound to the WebSocket: closing the tab closes the socket
// and kills the process. There is no cross-disconnect session persistence.
//
// ponytail: no tmux/reattach. A dropped connection ends the session. Add a
// server-side PTY registry keyed by id (and detach the read pump from the conn)
// if reconnect-to-running-session is ever wanted.
package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/aymanbagabas/go-pty"
	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

// Deps are the terminal module's dependencies.
type Deps struct {
	BaseDir string // NEXUS_CC_BASE_DIR — allowlisted root for sessions/browsing
	Audit   *audit.Logger
}

// Module implements integrations.Module.
type Module struct {
	baseDir string
	audit   *audit.Logger
}

// New builds the terminal module. baseDir may be empty; in that case the
// endpoints respond with a clear "NEXUS_CC_BASE_DIR not set" error so the
// feature fails closed rather than browsing the whole filesystem.
func New(d Deps) *Module {
	return &Module{baseDir: strings.TrimSpace(d.BaseDir), audit: d.Audit}
}

func (m *Module) Name() string { return "terminal" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/dirs", m.handleDirs)
	r.Get("/ws", m.handleWS)     // interactive PTY terminal
	r.Get("/chat", m.handleChat) // structured stream-json agent
}

// Data feeds the aggregated /dashboard payload. The terminal is a full-page view
// rather than a console card, so it reports only whether the feature is wired —
// the frontend uses this to enable the TERMINAL tab.
func (m *Module) Data(_ context.Context) (any, error) {
	return map[string]any{"available": m.baseDir != ""}, nil
}

func (m *Module) base() (string, bool) { return m.baseDir, m.baseDir != "" }

// handleDirs lists immediate subdirectories under base/<path>, confined to base.
func (m *Module) handleDirs(w http.ResponseWriter, r *http.Request) {
	base, ok := m.base()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "NEXUS_CC_BASE_DIR is not set — set it to the folder Claude Code may work under")
		return
	}
	rel := r.URL.Query().Get("path")
	dirs, err := listDirs(base, rel)
	if err != nil {
		if errors.Is(err, errEscape) {
			writeErr(w, http.StatusForbidden, "path escapes base directory")
			return
		}
		writeErr(w, http.StatusBadRequest, "cannot list directory")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"path": rel, "dirs": dirs})
}

// resizeMsg is the only control message the client sends as a text frame; all
// other (binary) frames are raw keystrokes piped to the PTY.
type resizeMsg struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// handleWS upgrades to a WebSocket and runs an interactive `claude` session in
// the chosen directory. It is mounted behind RequireSession, so the upgrade only
// succeeds for an authenticated owner; the PTY runs with the server's full OS
// privileges, so this gate is the security boundary.
func (m *Module) handleWS(w http.ResponseWriter, r *http.Request) {
	base, ok := m.base()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "NEXUS_CC_BASE_DIR is not set")
		return
	}
	dir, err := resolve(base, r.URL.Query().Get("dir"))
	if err != nil {
		writeErr(w, http.StatusForbidden, "directory escapes base")
		return
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		writeErr(w, http.StatusBadRequest, "not a directory")
		return
	}

	// shell=1 opens a plain OS shell at the directory; otherwise the Claude Code
	// CLI. Both run with the server's full OS privileges — the session gate on
	// this route is the security boundary either way.
	shell := r.URL.Query().Get("shell") == "1"
	var bin, kind string
	if shell {
		bin, kind = shellBin(), "shell"
	} else {
		claudeBin, err := exec.LookPath("claude")
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "the `claude` CLI was not found on PATH")
			return
		}
		bin, kind = claudeBin, "claude"
	}

	// InsecureSkipVerify is NOT set: coder/websocket enforces same-origin by
	// default (Origin host must equal Host), an extra guard against cross-site
	// WebSocket hijacking on top of the session cookie.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already wrote the response
	}
	defer conn.CloseNow()

	m.audit.LogEvent(r.Context(), audit.EventTerminalOpen, kind+" terminal opened: "+dir)

	if err := m.runPTY(r.Context(), conn, bin, dir); err != nil {
		log.Printf("terminal: session ended: %v", err)
	}
}

// shellBin picks the interactive shell to spawn for a plain terminal.
func shellBin() string {
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("pwsh"); err == nil {
			return p
		}
		if p, err := exec.LookPath("powershell"); err == nil {
			return p
		}
		return "cmd.exe"
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/bash"
}

// runPTY wires the PTY and the WebSocket together until either side closes.
func (m *Module) runPTY(ctx context.Context, conn *websocket.Conn, bin, dir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ptmx, err := pty.New()
	if err != nil {
		return err
	}
	defer ptmx.Close()

	cmd := ptmx.CommandContext(ctx, bin)
	cmd.Dir = dir
	cmd.Env = sanitizedEnv()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap the child and tear everything down when it exits.
	go func() { _ = cmd.Wait(); cancel() }()

	// PTY -> browser: stream output as binary frames.
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					cancel()
					return
				}
			}
			if err != nil {
				cancel()
				return
			}
		}
	}()

	// browser -> PTY: binary frames are keystrokes; text frames are resize JSON.
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return nil // normal close or context cancel
		}
		switch typ {
		case websocket.MessageBinary:
			if _, err := ptmx.Write(data); err != nil {
				return err
			}
		case websocket.MessageText:
			var rs resizeMsg
			if json.Unmarshal(data, &rs) == nil && rs.Cols > 0 && rs.Rows > 0 {
				_ = ptmx.Resize(rs.Cols, rs.Rows) // width=cols, height=rows
			}
		}
	}
}

// sanitizedEnv returns the server environment with ANTHROPIC_API_KEY removed, so
// an API key in Nexus's own environment can never redirect the child's billing
// to the API. CLAUDE_CODE_OAUTH_TOKEN (if present) and the logged-in ~/.claude
// session are left intact — the CLI prefers the token, else the session, keeping
// usage on the Pro/Max subscription.
func sanitizedEnv() []string {
	src := os.Environ()
	out := make([]string, 0, len(src))
	for _, kv := range src {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
