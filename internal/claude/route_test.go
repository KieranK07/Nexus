package claude

import "testing"

func TestRoute(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		hard      bool
		wantModel string
	}{
		{"short simple stays on default", "what time is it in Tokyo?", false, ModelDefault},
		{"hard flag forces escalate", "hi", true, ModelEscalate},
		{"complexity keyword escalates", "analyze the tradeoffs between these two designs", false, ModelEscalate},
		{"why-question escalates", "why is the sky blue", false, ModelEscalate},
		{"long input escalates", longString(escalateChars + 1), false, ModelEscalate},
		{"just under length stays default", longString(escalateChars - 50), false, ModelDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, reason := Route(tc.input, tc.hard)
			if model != tc.wantModel {
				t.Fatalf("Route() model = %q (reason %q), want %q", model, reason, tc.wantModel)
			}
			if reason == "" {
				t.Error("expected a non-empty routing reason")
			}
		})
	}
}

// longString returns a string of n non-keyword characters.
func longString(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a' + byte(i%10) // digits-ish letters, no complexity keywords
	}
	return string(b)
}
