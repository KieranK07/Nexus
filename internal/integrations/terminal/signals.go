package terminal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// shellConn serializes writes to one shell WebSocket. The PTY-read goroutine
// (binary output) and the signal handler (text control frames) both write it, so
// every write goes through one mutex — coder/websocket forbids concurrent writes.
type shellConn struct {
	conn    *websocket.Conn
	ctx     context.Context
	writeMu sync.Mutex
}

func (s *shellConn) write(typ websocket.MessageType, b []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(s.ctx, typ, b)
}

// sigReg maps a per-session capability token to its live shell connection. A
// running shell registers on connect and drops on close.
var (
	sigMu  sync.Mutex
	sigReg = map[string]*shellConn{}
)

func registerSig(sig string, sc *shellConn) {
	sigMu.Lock()
	sigReg[sig] = sc
	sigMu.Unlock()
}

func unregisterSig(sig string) {
	sigMu.Lock()
	delete(sigReg, sig)
	sigMu.Unlock()
}

func lookupSig(sig string) *shellConn {
	sigMu.Lock()
	defer sigMu.Unlock()
	return sigReg[sig]
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// handleSignal receives the shell shim's loopback callbacks. The unguessable sig
// token (put in the child env, never leaves this box) is the capability — an
// unknown token is a silent no-op, so this endpoint is safe to serve without the
// session cookie the child process doesn't have. It forwards the cwd / launch
// event to that shell's browser as a text frame.
func (m *Module) handleSignal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Sig  string `json:"sig"`
		Kind string `json:"kind"`
		Dir  string `json:"dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sc := lookupSig(body.Sig)
	if sc != nil && (body.Kind == "cwd" || body.Kind == "claude") {
		payload, _ := json.Marshal(map[string]string{"nexus": body.Kind, "dir": body.Dir})
		_ = sc.write(websocket.MessageText, payload)
	}
	w.WriteHeader(http.StatusNoContent)
}
