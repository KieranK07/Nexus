package claudecli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Trimmed from a real `claude -p --output-format stream-json --verbose` run on a
// Max subscription (CLI 2.1.292).
const subscriptionStream = `{"type":"system","subtype":"init","session_id":"731b","model":"claude-opus-5-5","apiKeySource":"none","claude_code_version":"2.1.292"}
{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]},"session_id":"731b"}
{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1791396000,"rateLimitType":"five_hour","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.23,"resetsAt":1791396000},"seven_day":{"utilization":0.39,"resetsAt":1791788400}}},"session_id":"731b"}
{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"731b","total_cost_usd":0.042}
`

func parse(t *testing.T, s string) []Event {
	t.Helper()
	var out []Event
	if err := Stream(strings.NewReader(s), func(e Event) { out = append(out, e) }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEnvStripsAPICredentials(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "tok")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "subscription-token") // a subscription credential: keep
	t.Setenv("ANTHROPIC_API_KEY_HINT", "keep")                // prefix match must be exact
	env := strings.Join(Env(), "\n") + "\n"
	for _, gone := range []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN="} {
		if strings.Contains("\n"+env, "\n"+gone) {
			t.Errorf("%s leaked into the child env", gone)
		}
	}
	for _, kept := range []string{"CLAUDE_CODE_OAUTH_TOKEN=subscription-token", "ANTHROPIC_API_KEY_HINT=keep"} {
		if !strings.Contains(env, kept+"\n") {
			t.Errorf("%s was stripped", kept)
		}
	}
}

func TestVerdict(t *testing.T) {
	cases := []struct {
		name   string
		stream string
		ok     bool
		detail string
	}{
		{"subscription", subscriptionStream, true, "subscription login confirmed"},
		{"api key", strings.Replace(subscriptionStream, `"apiKeySource":"none"`, `"apiKeySource":"ANTHROPIC_API_KEY"`, 1), false, "apiKeySource=ANTHROPIC_API_KEY"},
		{"no usage windows", strings.Replace(subscriptionStream, `"unifiedWindows"`, `"other"`, 1), false, "unconfirmed"},
		{"logged out", `{"type":"system","subtype":"init","apiKeySource":"none"}
{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key · Please run /login"}
`, false, "Please run /login"},
		{"empty", "", false, "no init event"},
	}
	for _, c := range cases {
		b := Verdict(parse(t, c.stream))
		if b.OK != c.ok || !strings.Contains(b.Detail, c.detail) {
			t.Errorf("%s: ok=%v detail=%q, want ok=%v containing %q", c.name, b.OK, b.Detail, c.ok, c.detail)
		}
	}
}

func TestLimitDetection(t *testing.T) {
	ev := parse(t, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1791396000,"rateLimitType":"seven_day_opus"}}
{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1791396000"}
`)
	if !ev[0].RateLimit.Rejected() {
		t.Error("rejected rate_limit_event not detected")
	}
	if hit, at := LimitHit(ev[1]); !hit || at != 1791396000 {
		t.Errorf("LimitHit = %v, %d", hit, at)
	}
	if hit, _ := LimitHit(Event{Type: "result", IsError: true, Result: "You've hit your limit · resets 3pm"}); !hit {
		t.Error("newer limit text not detected")
	}
	if hit, _ := LimitHit(Event{Type: "result", IsError: true, Result: "Invalid API key"}); hit {
		t.Error("non-limit error flagged as a limit")
	}
	// A resume of a pruned session reports in errors[], with an empty result.
	gone := parse(t, `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["No conversation found with session ID: 0000"]}`+"\n")
	if !strings.Contains(gone[0].ErrText(), "No conversation found") {
		t.Errorf("ErrText = %q", gone[0].ErrText())
	}
}

// TestSelfTestStripsKey runs SelfTest against a fake CLI that reports an API
// key whenever ANTHROPIC_API_KEY reaches it. With the key set in the server's
// environment, the self-test must still pass: proof the child never sees it.
func TestSelfTestStripsKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a shell script")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "claude")
	stream := strings.ReplaceAll(subscriptionStream, `"apiKeySource":"none"`, `"apiKeySource":"$SRC"`)
	script := "#!/bin/sh\nSRC=none\n[ -n \"$ANTHROPIC_API_KEY\" ] && SRC=ANTHROPIC_API_KEY\ncat <<EOF\n" + stream + "EOF\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-should-never-reach-the-cli")

	b, rl := SelfTest(context.Background(), fake, dir)
	if !b.OK || b.APIKeySource != "none" {
		t.Fatalf("self-test = %+v; the API key reached the CLI", b)
	}
	if rl == nil || rl.Windows["five_hour"].Utilization != 0.23 {
		t.Errorf("usage windows not returned: %+v", rl)
	}
}
