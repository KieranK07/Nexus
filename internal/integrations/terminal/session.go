package terminal

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/aymanbagabas/go-pty"
	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"nexus/internal/claudecli"
)

// session.go adds persistent shell sessions: a PTY keyed by a client-supplied id
// whose lifetime is decoupled from any single WebSocket. The PTY runs on a
// background context and a long-lived reader appends output to a scrollback ring;
// a browser attaches to stream live output (replaying the ring first so a
// reloaded tab shows recent state) and detaches on disconnect WITHOUT killing the
// process. The session ends only when the shell exits, the tab is explicitly
// closed (DELETE /session/{id}), or it sits detached past idleKill.
//
// ponytail: one 256KB scrollback ring + a raw replay (not a real scrollback
// model), single attachment at a time, lazy idle reaping on connect. Enough to
// survive reloads/tunnel blips; not a full multiplexer.

const (
	scrollCap = 256 * 1024     // bytes of recent PTY output kept for reattach replay
	idleKill  = 24 * time.Hour // detached-this-long sessions are reaped on next connect
)

// ptySession is one persistent shell process and its (at most one) attached
// browser connection.
type ptySession struct {
	id     string
	sig    string // capability token in the child env; stable across reattach
	ptmx   pty.Pty
	cancel context.CancelFunc

	mu         sync.Mutex
	scroll     []byte
	attached   *shellConn
	detachedAt time.Time
	dead       bool
}

// serveShell attaches the connection to an existing session with this id, or
// spawns a new one, then pumps the socket until it closes (detaching, not
// killing). Reattach reuses the running PTY and its original sig — the freshly
// generated sig passed here is only used when spawning.
func (m *Module) serveShell(reqCtx context.Context, conn *websocket.Conn, id, bin, dir, sig string, args ...string) {
	m.sweepIdle()

	m.sessMu.Lock()
	s := m.sessions[id]
	if s == nil || s.isDead() {
		ns, err := m.spawnSession(id, bin, dir, sig, args...)
		if err != nil {
			m.sessMu.Unlock()
			_ = conn.Close(websocket.StatusInternalError, "could not start session")
			return
		}
		s = ns
		m.sessions[id] = s
	}
	m.sessMu.Unlock()

	s.attach(&shellConn{conn: conn, ctx: reqCtx})
	s.pump(reqCtx, conn)
}

// spawnSession starts a PTY on a background context (so it survives the socket)
// and launches the long-lived reader. Caller holds sessMu.
func (m *Module) spawnSession(id, bin, dir, sig string, args ...string) (*ptySession, error) {
	ptmx, err := pty.New()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := ptmx.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	env := claudecli.Env()
	if sig != "" {
		env = append(env, "NEXUS_SIG="+sig, "NEXUS_ORIGIN="+m.selfURL)
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		cancel()
		_ = ptmx.Close()
		return nil, err
	}
	s := &ptySession{id: id, sig: sig, ptmx: ptmx, cancel: cancel}
	go func() { _ = cmd.Wait(); cancel() }() // reap the child, then unblock the reader
	go m.readLoop(s)
	return s, nil
}

// readLoop streams PTY output into the scrollback ring and to the attached
// connection (if any) for the session's whole life. On PTY EOF the session is
// marked dead, dropped from the registry, and its connection is closed with a
// reason the browser uses to stop reconnecting.
func (m *Module) readLoop(s *ptySession) {
	buf := make([]byte, 32*1024)
	for {
		n, rerr := s.ptmx.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.scroll = appendScroll(s.scroll, buf[:n])
			conn := s.attached
			s.mu.Unlock()
			if conn != nil {
				if werr := conn.write(websocket.MessageBinary, buf[:n]); werr != nil {
					s.detach(conn.conn) // bad socket; keep the PTY, await reattach
				}
			}
		}
		if rerr != nil {
			break
		}
	}

	s.mu.Lock()
	s.dead = true
	conn := s.attached
	s.mu.Unlock()
	_ = s.ptmx.Close()
	if s.sig != "" {
		unregisterSig(s.sig)
	}
	m.sessMu.Lock()
	delete(m.sessions, s.id)
	m.sessMu.Unlock()
	if conn != nil {
		_ = conn.conn.Close(websocket.StatusNormalClosure, "session ended")
	}
}

// pump feeds browser input to the PTY until the socket closes, then detaches.
func (s *ptySession) pump(ctx context.Context, conn *websocket.Conn) {
	defer s.detach(conn)
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if _, err := s.ptmx.Write(data); err != nil {
				return
			}
		case websocket.MessageText:
			var msg struct {
				Cols int  `json:"cols"`
				Rows int  `json:"rows"`
				Kill bool `json:"kill"`
			}
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			if msg.Kill { // tab closed intentionally → end the session
				s.cancel()
				return
			}
			if msg.Cols > 0 && msg.Rows > 0 {
				_ = s.ptmx.Resize(msg.Cols, msg.Rows) // width=cols, height=rows
			}
		}
	}
}

// attach makes sc the session's live connection, re-points the sig callback at
// it, and replays the scrollback so a reattached (or freshly loaded) terminal
// shows recent output.
func (s *ptySession) attach(sc *shellConn) {
	s.mu.Lock()
	s.attached = sc
	s.detachedAt = time.Time{}
	scroll := append([]byte(nil), s.scroll...)
	s.mu.Unlock()
	if s.sig != "" {
		registerSig(s.sig, sc)
	}
	if len(scroll) > 0 {
		_ = sc.write(websocket.MessageBinary, scroll)
	}
}

// detach clears the attachment if conn is still the current one, marking the
// session idle (eligible for reaping) but leaving the PTY running.
func (s *ptySession) detach(conn *websocket.Conn) {
	s.mu.Lock()
	if s.attached != nil && s.attached.conn == conn {
		s.attached = nil
		s.detachedAt = time.Now()
	}
	s.mu.Unlock()
}

func (s *ptySession) isDead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dead
}

// sweepIdle kills sessions that have sat detached longer than idleKill, so a
// closed-and-forgotten tab can't leak a shell process forever.
func (m *Module) sweepIdle() {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	for id, s := range m.sessions {
		s.mu.Lock()
		idle := s.attached == nil && !s.detachedAt.IsZero() && time.Since(s.detachedAt) > idleKill
		s.mu.Unlock()
		if idle {
			s.cancel() // readLoop will remove it from the map
			delete(m.sessions, id)
		}
	}
}

// handleKillSession ends a persistent session on explicit tab close.
func (m *Module) handleKillSession(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m.sessMu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.sessMu.Unlock()
	if s != nil {
		s.cancel()
	}
	w.WriteHeader(http.StatusNoContent)
}

// appendScroll appends b to buf, capping buf to the last scrollCap bytes (copying
// so the trimmed prefix can be garbage-collected).
func appendScroll(buf, b []byte) []byte {
	buf = append(buf, b...)
	if len(buf) > scrollCap {
		buf = append([]byte(nil), buf[len(buf)-scrollCap:]...)
	}
	return buf
}
