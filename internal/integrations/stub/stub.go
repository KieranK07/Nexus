// Package stub provides placeholder modules used to prove the integrations
// registry seam end-to-end before real modules exist. Each stub implements
// integrations.Module and self-describes a Card. Delete these once real modules
// (Gmail, Calendar, Net Worth, …) land; they exist only to demonstrate that
// registering a module makes a dashboard card appear with no other changes.
package stub

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/integrations"
)

// Module is a configurable placeholder integrations.Module.
type Module struct {
	name string
	card func() integrations.Card
}

// Register adds the demo stub modules to the registry. Adding (or removing) a
// line here is the ONLY change needed for its card to appear (or disappear).
func Register(reg *integrations.Registry) {
	reg.Register(&Module{name: "overview", card: overviewCard})
	reg.Register(&Module{name: "diagnostics", card: diagnosticsCard})
}

func (m *Module) Name() string { return m.name }

// Routes mounts the module's API routes (already scoped under /api/<name> and
// behind session auth). Stubs expose a trivial ping to show the seam works.
func (m *Module) Routes(r chi.Router) {
	r.Get("/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"module":"` + m.name + `","ok":true}`))
	})
}

// Data returns the dashboard payload for this module.
func (m *Module) Data(_ context.Context) (any, error) {
	return m.card(), nil
}

func overviewCard() integrations.Card {
	return integrations.Card{
		Title:    "Overview",
		Label:    "OVERVIEW",
		Status:   "STUB",
		Positive: true,
		Metrics: []integrations.Metric{
			{Label: "Modules", Value: "2", Delta: "registry", Positive: true},
			{Label: "Uptime", Value: time.Now().Format("15:04"), Delta: "local"},
			{Label: "Phase", Value: "2", Delta: "shell", Positive: true},
		},
		Lines: []string{
			"This card is rendered from the module registry,",
			"not hardcoded in the frontend.",
		},
		Note: "Placeholder module — remove when real modules land.",
	}
}

func diagnosticsCard() integrations.Card {
	return integrations.Card{
		Title:    "Diagnostics",
		Label:    "DIAGNOSTICS",
		Status:   "OK",
		Positive: true,
		Metrics: []integrations.Metric{
			{Label: "Session", Value: "valid", Positive: true},
			{Label: "CSP", Value: "strict", Positive: true},
			{Label: "Bind", Value: "127.0.0.1"},
		},
		Lines: []string{"Add a second stub and a card appears with zero", "frontend edits."},
		Note:  "Placeholder module.",
	}
}
