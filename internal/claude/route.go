package claude

import (
	"strconv"
	"strings"
)

// Routing heuristic (documented): Haiku is the default. We escalate to Sonnet
// when EITHER
//
//	(a) the caller passes hard=true (explicit override — always honored), OR
//	(b) the input looks "hard" by a cheap signal:
//	      - it is long (> escalateChars characters), which on Haiku's tokenizer
//	        is roughly escalateChars/4 tokens of context to reason over, OR
//	      - it contains a complexity keyword that tends to require multi-step
//	        reasoning (analyze, compare, explain why, plan, debug, …).
//
// The signal is intentionally simple and conservative: most short, factual
// questions stay on the cheap model; only genuinely involved asks pay for
// Sonnet. The caller can always force a model explicitly (hard flag), and the
// chosen model + reason are surfaced in the response metadata.
const escalateChars = 600

var complexityKeywords = []string{
	"analyze", "analyse", "compare", "explain why", "why does", "why is",
	"plan ", "strategy", "debug", "trade-off", "tradeoff", "pros and cons",
	"step by step", "step-by-step", "reason through", "design ",
}

// Route returns the model to use and a short human-readable reason for the
// decision (logged and returned to the UI as metadata).
func Route(input string, hard bool) (model, reason string) {
	if hard {
		return ModelEscalate, "explicit hard flag"
	}
	if len(input) > escalateChars {
		return ModelEscalate, "long input (>" + strconv.Itoa(escalateChars) + " chars)"
	}
	lower := strings.ToLower(input)
	for _, kw := range complexityKeywords {
		if strings.Contains(lower, kw) {
			return ModelEscalate, "complexity keyword: " + strings.TrimSpace(kw)
		}
	}
	return ModelDefault, "default (short, simple)"
}
