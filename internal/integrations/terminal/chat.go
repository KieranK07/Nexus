package terminal

import (
	"bufio"
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/coder/websocket"

	"nexus/internal/audit"
	"nexus/internal/claudecli"
)

// handleChat is the structured "agent" transport behind the chat UI. Unlike the
// PTY terminal, it runs `claude` in headless stream-json mode and is a *generic
// bidirectional pipe*: the browser owns the stream-json protocol end-to-end. Each
// client text frame is one complete stream-json message (a user turn with
// text/image content blocks, or a control_request like set_model /
// set_permission_mode / interrupt / initialize); we forward it to claude's stdin
// verbatim with a trailing newline. claude's newline-delimited JSON events stream
// back to the browser unchanged, where the frontend renders them as a real UI.
//
// This is the same subscription auth as the PTY path (API credentials stripped by claudecli.Env;
// stream-json bills against the Pro/Max 5-hour pool, verified). It launches with
// bypassed permissions — consistent with the full-access PTY terminal — since a
// headless agent has no interactive prompt to approve tool use.
func (m *Module) handleChat(w http.ResponseWriter, r *http.Request) {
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
	claudeBin, err := exec.LookPath("claude")
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the `claude` CLI was not found on PATH")
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	m.audit.LogEvent(r.Context(), audit.EventTerminalOpen, "claude chat opened: "+dir)

	cont := r.URL.Query().Get("continue") == "1"
	resume := strings.TrimSpace(r.URL.Query().Get("resume"))
	if err := runChat(r.Context(), conn, claudeBin, dir, cont, resume); err != nil {
		log.Printf("terminal: chat session ended: %v", err)
	}
}

func runChat(ctx context.Context, conn *websocket.Conn, claudeBin, dir string, cont bool, resume string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages", // emit token-level stream_event deltas for the typewriter
		"--permission-mode", "bypassPermissions",
	}
	switch {
	case resume != "":
		args = append(args, "--resume", resume) // reopen a specific past conversation
	case cont:
		args = append(args, "--continue") // resume the most recent conversation in dir
	}
	cmd := exec.CommandContext(ctx, claudeBin, args...)
	cmd.Dir = dir
	cmd.Env = claudecli.Env()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr // surface CLI diagnostics in the service log
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait(); cancel() }()

	// claude stdout (newline-delimited JSON events) -> browser, verbatim. Tool
	// outputs can be large, so read with an unbounded buffered reader rather than
	// a line-capped Scanner.
	go func() {
		br := bufio.NewReaderSize(stdout, 1<<16)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 1 {
				if werr := conn.Write(ctx, websocket.MessageText, line); werr != nil {
					cancel()
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					log.Printf("terminal: chat stdout: %v", err)
				}
				cancel()
				return
			}
		}
	}()

	// browser -> claude stdin: each text frame is one complete stream-json
	// message, forwarded verbatim with a trailing newline. The frontend owns the
	// protocol (user turns, control_requests); we don't parse or validate here.
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			_ = stdin.Close()
			return nil
		}
		if len(data) == 0 {
			continue
		}
		if _, err := stdin.Write(append(data, '\n')); err != nil {
			return err
		}
	}
}
