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
// Shell sessions can PERSIST across disconnects: when the client passes a
// `session` id, the PTY is registered in a server-side table (session.go) and its
// lifetime is decoupled from the socket, so a reloaded tab / dropped connection
// reattaches to the still-running shell (scrollback replayed) instead of a dead
// one. Without a session id the PTY is ephemeral and bound to the socket (runPTY).
package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/aymanbagabas/go-pty"
	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

// Deps are the terminal module's dependencies.
type Deps struct {
	BaseDir string // NEXUS_CC_BASE_DIR — allowlisted root for sessions/browsing
	SelfURL string // loopback base URL (http://127.0.0.1:PORT) the shell shim calls back on
	Audit   *audit.Logger
}

// Module implements integrations.Module.
type Module struct {
	baseDir string
	selfURL string
	audit   *audit.Logger

	// Persistent shell sessions, keyed by a client-supplied id, so a PTY survives
	// a tab reload / dropped socket and the browser can reattach to it (see
	// session.go). Only used when a `session` id is passed; otherwise a session is
	// ephemeral (bound to the socket, via runPTY).
	sessMu   sync.Mutex
	sessions map[string]*ptySession
}

// New builds the terminal module. baseDir may be empty; in that case the
// endpoints respond with a clear "NEXUS_CC_BASE_DIR not set" error so the
// feature fails closed rather than browsing the whole filesystem.
func New(d Deps) *Module {
	return &Module{
		baseDir:  strings.TrimSpace(d.BaseDir),
		selfURL:  strings.TrimRight(d.SelfURL, "/"),
		audit:    d.Audit,
		sessions: map[string]*ptySession{},
	}
}

// MountPublic registers the shell signal endpoint outside the session gate. The
// interactive shell's `claude`/prompt shim POSTs here over loopback carrying a
// random per-session token (it has no session cookie); the token, not a cookie,
// is the capability. See handleSignal.
func (m *Module) MountPublic(r chi.Router) {
	r.Post("/term-signal", m.handleSignal)
}

func (m *Module) Name() string { return "terminal" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/dirs", m.handleDirs)
	r.Get("/ws", m.handleWS)                       // interactive PTY terminal
	r.Get("/chat", m.handleChat)                   // structured stream-json agent
	r.Get("/chats", m.handleChatList)              // past GUI conversations (all projects)
	r.Get("/chat-log", m.handleChatLog)            // one conversation's transcript
	r.Delete("/session/{id}", m.handleKillSession) // end a persistent shell session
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
	dir, err := launchDir(base, r.URL.Query().Get("dir"))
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
	var bin, kind, sig string
	var args []string
	if shell {
		bin, kind = shellBin(), "shell"
		args = shellArgs(bin)
		if args != nil {
			sig = randHex(16) // capability token for the shell's loopback signal callbacks
		}
	} else {
		claudeBin, err := exec.LookPath("claude")
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "the `claude` CLI was not found on PATH")
			return
		}
		bin, kind = claudeBin, "claude"
		// continue=1 resumes the most recent conversation in this directory.
		if r.URL.Query().Get("continue") == "1" {
			args = append(args, "--continue")
		}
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

	// A `session` id opts into a persistent PTY that outlives this socket (reload/
	// reattach); without one the PTY is bound to the socket and dies with it.
	if id := strings.TrimSpace(r.URL.Query().Get("session")); id != "" {
		m.serveShell(r.Context(), conn, id, bin, dir, sig, args...)
	} else if err := m.runPTY(r.Context(), conn, bin, dir, sig, args...); err != nil {
		log.Printf("terminal: session ended: %v", err)
	}
}

// psSetup is injected into an interactive PowerShell so the browser terminal can
// do two things a raw shell can't. Both go over a loopback HTTP side channel
// (NOT the terminal stream — ConPTY rewrites the child's VT output and eats
// custom escape sequences), keyed by the NEXUS_SIG token the server put in the
// child env: (1) the prompt override POSTs the live cwd before every prompt so
// the browser can animate directory changes; (2) a `claude` shim POSTs a launch
// signal (the browser opens the GUI session) instead of running, while
// `claude -cli` execs the real CLI in place. `nxsig` fires the POST async via a
// throwaway WebClient so the prompt never blocks.
const psSetup = `function global:nxsig($k){ try { $w = New-Object System.Net.WebClient; $w.Headers['Content-Type'] = 'application/json'; $d = $PWD.Path -replace '\\','/'; $j = '{"sig":"' + $env:NEXUS_SIG + '","kind":"' + $k + '","dir":"' + $d + '"}'; $w.UploadStringAsync(([Uri]($env:NEXUS_ORIGIN + '/api/term-signal')), 'POST', $j) } catch {} }; function global:prompt { nxsig 'cwd'; return 'NEXUS ❯ ' }; function global:claude { if (($args -contains '-cli') -or ($args -contains '--cli')) { $a = @($args | Where-Object { $_ -ne '-cli' -and $_ -ne '--cli' }); $c = Get-Command claude -All | Where-Object { $_.CommandType -ne 'Function' } | Select-Object -First 1; & $c @a } else { nxsig 'claude' } }`

// shellArgs returns the launch args that inject psSetup into PowerShell.
// -ExecutionPolicy Bypass stops a script-disabled machine from erroring on the
// user's own profile. Other shells (cmd.exe, unix) get no shim — `claude` there
// just runs normally.
func shellArgs(bin string) []string {
	b := strings.ToLower(filepath.Base(bin))
	if strings.HasPrefix(b, "pwsh") || strings.HasPrefix(b, "powershell") {
		return []string{"-NoLogo", "-ExecutionPolicy", "Bypass", "-NoExit", "-Command", psSetup}
	}
	return nil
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

// runPTY wires the PTY and the WebSocket together until either side closes. When
// sig is non-empty the connection is registered under it so the shell's loopback
// signal callbacks (cwd / launch) can push text frames to this same browser.
func (m *Module) runPTY(ctx context.Context, conn *websocket.Conn, bin, dir, sig string, args ...string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sc := &shellConn{conn: conn, ctx: ctx}
	if sig != "" {
		registerSig(sig, sc)
		defer unregisterSig(sig)
	}

	ptmx, err := pty.New()
	if err != nil {
		return err
	}
	defer ptmx.Close()

	cmd := ptmx.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	env := sanitizedEnv()
	if sig != "" {
		env = append(env, "NEXUS_SIG="+sig, "NEXUS_ORIGIN="+m.selfURL)
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap the child and tear everything down when it exits.
	go func() { _ = cmd.Wait(); cancel() }()

	// PTY -> browser: stream output as binary frames (serialized with signal
	// writes through sc so the two goroutines never write the conn concurrently).
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if werr := sc.write(websocket.MessageBinary, buf[:n]); werr != nil {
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
