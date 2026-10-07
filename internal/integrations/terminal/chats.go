package terminal

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// chats.go lets the console list and reopen past GUI Claude Code conversations.
// The CLI stores every session as ~/.claude/projects/<encoded-cwd>/<id>.jsonl —
// the file stem is the session id, and each record carries the real cwd. We list
// them (newest first, with a title from the first user turn) and serve a single
// transcript so the browser can render the history before resuming it live
// (?resume=<id> on /chat).

// nonAlnum matches Claude Code's project-dir encoding: every non-alphanumeric
// character of the cwd becomes '-' (e.g. C:\Users\Kieran\Nexus → C--Users-Kieran-Nexus).
var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// sessionID guards the client-supplied id used in a filename (uuid-shaped).
var sessionID = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)

func projectsDir() (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(home, ".claude", "projects"), true
}

type chatSession struct {
	ID    string `json:"id"`
	Dir   string `json:"dir"`
	Title string `json:"title"`
	Time  string `json:"time"` // RFC3339 last-modified, for "recent first"
}

// handleChatList returns recent Claude Code sessions across all projects, newest
// first, so the console can offer "open an old conversation".
func (m *Module) handleChatList(w http.ResponseWriter, r *http.Request) {
	root, ok := projectsDir()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "could not locate ~/.claude/projects")
		return
	}
	projects, _ := os.ReadDir(root)
	var out []chatSession
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		sub := filepath.Join(root, p.Name())
		files, _ := os.ReadDir(sub)
		for _, f := range files {
			name := f.Name()
			if f.IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			cwd, title := scanSession(filepath.Join(sub, name))
			if cwd == "" {
				continue // not a real conversation (no cwd record)
			}
			if filepath.Base(cwd) == "advisor-sandbox" {
				continue // the ADVISOR tab's headless sessions; they live in its own history
			}
			if title == "" {
				title = "(untitled)"
			}
			out = append(out, chatSession{
				ID:    strings.TrimSuffix(name, ".jsonl"),
				Dir:   cwd,
				Title: title,
				Time:  info.ModTime().UTC().Format(time.RFC3339),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	if len(out) > 60 {
		out = out[:60] // most recent 60 is plenty for a picker
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// scanSession reads the head of a transcript for its cwd and a title (the first
// user turn). It stops as soon as both are found, so huge transcripts aren't read
// whole just to list them.
func scanSession(path string) (cwd, title string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024) // transcript lines can be large
	for n := 0; sc.Scan() && n < 400; n++ {
		var rec struct {
			Type    string `json:"type"`
			Cwd     string `json:"cwd"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		if rec.Cwd != "" && cwd == "" {
			cwd = rec.Cwd
		}
		if title == "" && rec.Type == "user" {
			title = firstUserText(rec.Message.Content)
		}
		if cwd != "" && title != "" {
			break
		}
	}
	return cwd, title
}

// firstUserText pulls a short title from a user message's content, which is
// either a plain string or an array of blocks. Slash-command/meta turns (wrapped
// in <...> tags) are skipped so the title is a real prompt.
func firstUserText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) != nil {
			return ""
		}
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				s = b.Text
				break
			}
		}
	}
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "<") {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ") // collapse whitespace/newlines
	if len(s) > 90 {
		s = s[:90] + "…"
	}
	return s
}

// handleChatLog streams one session's transcript so the browser can render its
// history before resuming it. id is validated to a uuid shape and dir is encoded
// the same way the CLI stores it, so neither can escape ~/.claude/projects.
func (m *Module) handleChatLog(w http.ResponseWriter, r *http.Request) {
	root, ok := projectsDir()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "could not locate ~/.claude/projects")
		return
	}
	id := r.URL.Query().Get("id")
	dir := r.URL.Query().Get("dir")
	if !sessionID.MatchString(id) || dir == "" {
		writeErr(w, http.StatusBadRequest, "id and dir are required")
		return
	}
	path := filepath.Join(root, nonAlnum.ReplaceAllString(dir, "-"), id+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/x-ndjson")
	_, _ = io.Copy(w, f)
}
