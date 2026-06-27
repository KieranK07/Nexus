package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"nexus/internal/integrations"
)

// moduleTimeout bounds each module's Data call so one slow integration (e.g. a
// hanging Google API request) can't stall or blank the whole dashboard. It is a
// var so tests can shorten it.
var moduleTimeout = 6 * time.Second

// dashboardResponse is the payload the shell renders: a greeting, a placeholder
// market ticker, and one entry per registered module.
type dashboardResponse struct {
	Greeting greeting        `json:"greeting"`
	Ticker   []tickerItem    `json:"ticker"`
	Modules  []modulePayload `json:"modules"`
}

type greeting struct {
	Line string `json:"line"` // serif-italic hero line
	Sub  string `json:"sub"`  // mono sub-line (date)
}

type tickerItem struct {
	Symbol   string `json:"symbol"`
	Value    string `json:"value"`
	Delta    string `json:"delta"`
	Positive bool   `json:"positive"`
}

type modulePayload struct {
	Name string `json:"name"`
	Card any    `json:"card"`
}

// handleDashboard aggregates every registered module's Data payload. Modules run
// concurrently, each under its own timeout: a module that errors, times out, or
// panics is skipped (logged) rather than failing the whole dashboard, so one bad
// or slow module can't blank — or hang — the screen.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	now := time.Now()

	mods := s.registry.Modules()
	slots := make([]modulePayload, len(mods)) // index-keyed to preserve order
	var wg sync.WaitGroup
	for i, m := range mods {
		wg.Add(1)
		go func(i int, m integrations.Module) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("dashboard: module %q panicked: %v", m.Name(), rec)
				}
			}()
			ctx, cancel := context.WithTimeout(r.Context(), moduleTimeout)
			defer cancel()
			data, err := m.Data(ctx)
			if err != nil {
				log.Printf("dashboard: module %q skipped: %v", m.Name(), err)
				return
			}
			slots[i] = modulePayload{Name: m.Name(), Card: data}
		}(i, m)
	}
	wg.Wait()

	modules := make([]modulePayload, 0, len(mods))
	for _, p := range slots {
		if p.Name != "" { // unset slots are skipped modules
			modules = append(modules, p)
		}
	}

	resp := dashboardResponse{
		Greeting: greeting{
			Line: greetingLine(now),
			Sub:  now.Format("Monday, 2 January 2006 · 15:04"),
		},
		// Placeholder ticker values — a market module will feed these later.
		Ticker: []tickerItem{
			{Symbol: "BTC", Value: "—", Delta: "—", Positive: true},
			{Symbol: "NDX", Value: "—", Delta: "—", Positive: true},
			{Symbol: "XAU", Value: "—", Delta: "—", Positive: false},
		},
		Modules: modules,
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func greetingLine(t time.Time) string {
	switch h := t.Hour(); {
	case h < 5:
		return "Still up."
	case h < 12:
		return "Good morning."
	case h < 18:
		return "Good afternoon."
	default:
		return "Good evening."
	}
}
