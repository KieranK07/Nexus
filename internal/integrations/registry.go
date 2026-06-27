// Package integrations defines the Module interface and registry that every
// Nexus capability plugs into. Modules self-register; the server mounts their
// routes and the dashboard pulls their Data payloads. This interface is the
// seam that makes new capabilities (homelab, weather, Spotify, Whisper sidecar)
// drop-in rather than rewrites.
//
// Phase 0 ships only the interface and registry. Concrete modules (Gmail,
// Calendar, Net Worth, Habits, Tasks, Weekly Review, Nutrition) arrive in later
// phases as packages under internal/integrations/.
package integrations

import (
	"context"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

// Module is the contract every Nexus capability implements.
type Module interface {
	// Name is the stable identifier used for routing and the dashboard card.
	Name() string

	// Routes mounts the module's HTTP routes onto the provided router. The
	// router is already scoped under /api/<name> and behind auth.
	Routes(r chi.Router)

	// Data returns the dashboard payload for this module. It must be cheap and
	// safe to call on every dashboard render; cache internally as needed.
	Data(ctx context.Context) (any, error)
}

// ScheduledJob is an optional capability: a module may also implement Jobs to
// register periodic work (price refresh, weekly summarizer, staleness nudges).
type ScheduledJob struct {
	Name     string
	Interval time.Duration
	Run      func(ctx context.Context) error
}

// Scheduler is implemented by modules that need periodic jobs.
type Scheduler interface {
	Jobs() []ScheduledJob
}

// Registry holds the set of registered modules.
type Registry struct {
	mu      sync.RWMutex
	modules map[string]Module
	order   []string
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{modules: map[string]Module{}}
}

// Register adds a module. Registering a duplicate name panics, since that is a
// programming error caught at startup.
func (r *Registry) Register(m Module) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := m.Name()
	if _, exists := r.modules[name]; exists {
		panic("integrations: duplicate module name " + name)
	}
	r.modules[name] = m
	r.order = append(r.order, name)
}

// Modules returns the registered modules in registration order.
func (r *Registry) Modules() []Module {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Module, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.modules[name])
	}
	return out
}

// Get returns a module by name and whether it was found.
func (r *Registry) Get(name string) (Module, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.modules[name]
	return m, ok
}
