package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"nexus/internal/integrations"
)

// fakeModule is a minimal integrations.Module for exercising the generic tools.
type fakeModule struct{ name string }

func (f fakeModule) Name() string                      { return f.name }
func (f fakeModule) Routes(chi.Router)                 {}
func (f fakeModule) Data(context.Context) (any, error) { return map[string]any{"ok": f.name}, nil }

// detailModule additionally implements Detailer, so query should prefer MCPData.
type detailModule struct{ fakeModule }

func (detailModule) MCPData(context.Context) (any, error) {
	return map[string]any{"roth": "$1,234.00"}, nil
}

func newTestHandler(reg *integrations.Registry) *Handler {
	return New("https://dash.example.com", "secret", reg, nil, nil)
}

func TestPKCE(t *testing.T) {
	// RFC 7636 appendix B test vector.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !pkceOK(verifier, challenge) {
		t.Fatal("valid verifier rejected")
	}
	if pkceOK("wrong", challenge) {
		t.Fatal("wrong verifier accepted")
	}
	if !pkceOK("anything", "") {
		t.Fatal("empty challenge should skip PKCE")
	}
}

func TestTokenRoundTrip(t *testing.T) {
	h := newTestHandler(integrations.NewRegistry())
	tok := h.signToken("access", accessTTL)
	if !h.verifyToken(tok, "access") {
		t.Fatal("freshly signed access token rejected")
	}
	if h.verifyToken(tok, "refresh") {
		t.Fatal("access token accepted as refresh (wrong type)")
	}
	if h.verifyToken(tok+"x", "access") {
		t.Fatal("tampered token accepted")
	}
	// A token signed with a different secret must not verify.
	other := New("https://dash.example.com", "different", integrations.NewRegistry(), nil, nil)
	if h.verifyToken(other.signToken("access", accessTTL), "access") {
		t.Fatal("token from a different signing key accepted")
	}
}

func TestToolsCall(t *testing.T) {
	reg := integrations.NewRegistry()
	reg.Register(fakeModule{name: "terminal"})
	reg.Register(detailModule{fakeModule{name: "networth"}})
	h := newTestHandler(reg)
	ctx := context.Background()

	// list_sources returns registered names.
	res := h.toolsCall(ctx, []byte(`{"name":"list_sources"}`), "test")
	if txt := text(t, res); !strings.Contains(txt, "terminal") || !strings.Contains(txt, "networth") {
		t.Fatalf("list_sources = %q", txt)
	}

	// query on a plain module returns Data().
	res = h.toolsCall(ctx, []byte(`{"name":"query","arguments":{"source":"terminal"}}`), "test")
	if txt := text(t, res); !strings.Contains(txt, `"ok": "terminal"`) {
		t.Fatalf("query(terminal) = %q", txt)
	}

	// query on a Detailer returns the richer MCPData (the Roth breakdown).
	res = h.toolsCall(ctx, []byte(`{"name":"query","arguments":{"source":"networth"}}`), "test")
	if txt := text(t, res); !strings.Contains(txt, `"roth": "$1,234.00"`) {
		t.Fatalf("query(networth) should use MCPData, got %q", txt)
	}

	// unknown source is an error result, not a panic.
	res = h.toolsCall(ctx, []byte(`{"name":"query","arguments":{"source":"nope"}}`), "test")
	if m := res.(map[string]any); m["isError"] != true {
		t.Fatal("unknown source should be an error result")
	}
}

func text(t *testing.T, res any) string {
	t.Helper()
	content := res.(map[string]any)["content"].([]any)
	return content[0].(map[string]any)["text"].(string)
}
