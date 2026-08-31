// Package control is the process/service Control module: the owner registers
// "targets" — each a set of shell commands (a check, plus optional start/stop)
// — and Nexus polls every check on an interval so the dashboard always knows
// what is up and what is down. It's the operator's grip on the box: Docker, the
// Docker daemon, the Cloudflare tunnel, Nexus itself, anything scriptable.
//
// SECURITY: this runs arbitrary shell commands as the Nexus user. That is the
// whole point (it's a control panel for the owner's own machine) and it is no
// more powerful than the Terminal module's PTY. It is gated by the same
// boundary: session + CSRF on every route, and every run is audited.
//
// ponytail: status is in-memory (lost on restart, repopulated on the next
// poll), checks run sequentially. Persist status / parallelize only if the
// target list ever grows past a handful.
package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/integrations"
)

const (
	checkInterval = 30 * time.Second
	cmdTimeout    = 30 * time.Second
	maxOutput     = 4000 // truncate captured output so a chatty command can't bloat memory/JSON
)

// Deps are the Control module's dependencies.
type Deps struct {
	DB    *sql.DB
	Audit *audit.Logger
}

// Module implements integrations.Module and integrations.Scheduler.
type Module struct {
	db    *sql.DB
	audit *audit.Logger

	mu     sync.RWMutex
	status map[int64]*health // last-known check result, keyed by target id
}

type health struct {
	up        bool
	output    string
	checkedAt time.Time
	hasResult bool
}

// New builds the Control module.
func New(d Deps) *Module {
	return &Module{db: d.DB, audit: d.Audit, status: map[int64]*health{}}
}

func (m *Module) Name() string { return "control" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/targets", m.handleList)
	r.Post("/targets", m.handleCreate)
	r.Delete("/targets/{id}", m.handleDelete)
	r.Post("/targets/{id}/action", m.handleAction)
}

// Data feeds the dashboard a one-glance up/down tally.
func (m *Module) Data(ctx context.Context) (any, error) {
	ts, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	up, down := 0, 0
	for _, t := range ts {
		switch {
		case !t.HasResult:
		case t.Up:
			up++
		default:
			down++
		}
	}
	return map[string]any{"label": "CONTROL", "title": "Processes", "total": len(ts), "up": up, "down": down}, nil
}

// Jobs polls every target's check command on a fixed interval.
func (m *Module) Jobs() []integrations.ScheduledJob {
	return []integrations.ScheduledJob{{
		Name:     "control-healthcheck",
		Interval: checkInterval,
		Run:      m.pollAll,
	}}
}

// target is a DB row merged with its last-known health for the API.
type target struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CheckCmd   string `json:"checkCmd"`
	StartCmd   string `json:"startCmd"`
	StopCmd    string `json:"stopCmd"`
	Up         bool   `json:"up"`
	HasResult  bool   `json:"hasResult"`
	LastOutput string `json:"lastOutput"`
	CheckedAt  string `json:"checkedAt"`
}

func (m *Module) list(ctx context.Context) ([]target, error) {
	rows, err := m.db.QueryContext(ctx,
		`SELECT id, name, check_cmd, start_cmd, stop_cmd FROM control_targets ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.ID, &t.Name, &t.CheckCmd, &t.StartCmd, &t.StopCmd); err != nil {
			return nil, err
		}
		m.mu.RLock()
		if h := m.status[t.ID]; h != nil {
			t.Up, t.HasResult, t.LastOutput = h.up, h.hasResult, h.output
			t.CheckedAt = h.checkedAt.Format(time.RFC3339)
		}
		m.mu.RUnlock()
		out = append(out, t)
	}
	return out, rows.Err()
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) {
	ts, err := m.list(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not list targets"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": ts})
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		CheckCmd string `json:"checkCmd"`
		StartCmd string `json:"startCmd"`
		StopCmd  string `json:"stopCmd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	res, err := m.db.ExecContext(r.Context(),
		`INSERT INTO control_targets (name, check_cmd, start_cmd, stop_cmd, sort_order)
		 VALUES (?, ?, ?, ?, COALESCE((SELECT MAX(sort_order) FROM control_targets), 0) + 10)`,
		strings.TrimSpace(in.Name), strings.TrimSpace(in.CheckCmd), strings.TrimSpace(in.StartCmd), strings.TrimSpace(in.StopCmd))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not add target"})
		return
	}
	id, _ := res.LastInsertId()
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "control target added: "+in.Name)
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if _, err := m.db.ExecContext(r.Context(), `DELETE FROM control_targets WHERE id = ?`, id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete target"})
		return
	}
	m.mu.Lock()
	delete(m.status, id)
	m.mu.Unlock()
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "control target deleted: "+strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAction runs one of a target's commands. action is "check", "start", or
// "stop". A check updates the cached health; start/stop are fire-and-report and
// the next poll (or a manual check) refreshes status.
func (m *Module) handleAction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)

	var name, checkCmd, startCmd, stopCmd string
	row := m.db.QueryRowContext(r.Context(),
		`SELECT name, check_cmd, start_cmd, stop_cmd FROM control_targets WHERE id = ?`, id)
	if err := row.Scan(&name, &checkCmd, &startCmd, &stopCmd); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "target not found"})
		return
	}

	var cmd string
	switch in.Action {
	case "check":
		cmd = checkCmd
	case "start":
		cmd = startCmd
	case "stop":
		cmd = stopCmd
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be check, start, or stop"})
		return
	}
	if strings.TrimSpace(cmd) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no " + in.Action + " command set for this target"})
		return
	}

	m.audit.LogEvent(r.Context(), audit.EventStateChange, "control "+in.Action+": "+name)
	out, code := runCmd(r.Context(), cmd)
	up := code == 0

	if in.Action == "check" {
		m.set(id, up, out)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": up, "exitCode": code, "output": out, "up": up})
}

// pollAll runs every target's check command and caches the result.
func (m *Module) pollAll(ctx context.Context) error {
	rows, err := m.db.QueryContext(ctx, `SELECT id, check_cmd FROM control_targets WHERE check_cmd != ''`)
	if err != nil {
		return err
	}
	type job struct {
		id  int64
		cmd string
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.cmd); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	rows.Close()

	for _, j := range jobs {
		out, code := runCmd(ctx, j.cmd)
		m.set(j.id, code == 0, out)
	}
	return nil
}

func (m *Module) set(id int64, up bool, output string) {
	m.mu.Lock()
	m.status[id] = &health{up: up, output: output, checkedAt: time.Now(), hasResult: true}
	m.mu.Unlock()
}

// runCmd runs a shell command with a timeout and returns its combined output
// (truncated) and exit code. A non-zero/failed exit yields a non-zero code.
func runCmd(ctx context.Context, command string) (string, int) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	var c *exec.Cmd
	if runtime.GOOS == "windows" {
		c = exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		c = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	// Without WaitDelay, a command that spawns a surviving grandchild (the seeded
	// Start-Process 'Docker Desktop.exe' does exactly this) leaves the inherited
	// output pipes open, so Wait blocks past the context deadline and wedges this
	// goroutine forever — freezing every target's healthcheck, not just this one.
	c.WaitDelay = 2 * time.Second
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if len(s) > maxOutput {
		s = s[:maxOutput] + "\n…(truncated)"
	}

	code := 0
	if err != nil {
		code = 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		if s == "" {
			s = err.Error()
		}
	}
	return s, code
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
