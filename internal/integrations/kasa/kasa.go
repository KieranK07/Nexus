// Package kasa is the Home (smart-home) module: it discovers and controls
// TP-Link Kasa devices — plugs, switches, bulbs — directly over the LAN with no
// hub and no cloud account. Discovery is a unicast get_sysinfo sweep; control is
// a single TCP command (see protocol.go).
//
// SECURITY: same trust boundary as the Control/Terminal modules — every route is
// behind session + CSRF, and every on/off is audited. The blast radius is the
// owner's own LAN sockets on port 9999; nothing is exposed and no creds exist.
package kasa

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/integrations"
)

const (
	discoverTimeout = 1500 * time.Millisecond
	cmdTimeout      = 4 * time.Second
)

// device is one discovered Kasa device.
type device struct {
	ID        string `json:"id"`
	Alias     string `json:"alias"`
	Model     string `json:"model"`
	Kind      string `json:"kind"` // plug | bulb
	On        bool   `json:"on"`
	Host      string `json:"host"`
	AppServer string `json:"-"` // cloud regional server for passthrough (cloud mode only)
}

// Deps are the Home module's dependencies.
type Deps struct {
	Audit *audit.Logger
	// CloudUser/CloudPass enable TP-Link cloud control (reaches devices on any
	// network). When empty, the module uses local LAN discovery instead.
	CloudUser string
	CloudPass string
}

// Module implements integrations.Module.
type Module struct {
	audit *audit.Logger
	cloud *cloudClient // nil => local LAN mode

	mu      sync.RWMutex
	devices map[string]device // id -> last-seen device (lookup for toggle)
}

// New builds the Home module. With TP-Link cloud credentials it controls devices
// through the cloud; otherwise it falls back to local LAN discovery.
func New(d Deps) *Module {
	m := &Module{audit: d.Audit, devices: map[string]device{}}
	if d.CloudUser != "" && d.CloudPass != "" {
		m.cloud = newCloud(d.CloudUser, d.CloudPass)
	}
	return m
}

func (m *Module) Name() string { return "kasa" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/devices", m.handleList)                // discover + return current devices
	r.Post("/devices/{id}/toggle", m.handleToggle) // turn one device on/off
}

// Data feeds the dashboard a cached device tally — no network so it's cheap to
// call on every render (discovery only happens on the Home tab's GET /devices).
func (m *Module) Data(ctx context.Context) (any, error) {
	m.mu.RLock()
	n := len(m.devices)
	on := 0
	for _, d := range m.devices {
		if d.On {
			on++
		}
	}
	m.mu.RUnlock()
	status := "—"
	if n > 0 {
		status = itoa3(on) + "/" + itoa3(n) + " on"
	}
	return integrations.Card{
		Title:  "Home",
		Label:  "HOME",
		Status: status,
		Lines:  []string{"TP-Link Kasa devices on the LAN."},
	}, nil
}

// handleList discovers devices on the LAN and returns them, caching hosts so a
// subsequent toggle can find the device by id.
func (m *Module) handleList(w http.ResponseWriter, r *http.Request) {
	var devs []device
	var err error
	if m.cloud != nil {
		devs, err = m.cloud.listDevices(r.Context())
	} else {
		devs, err = discover(discoverTimeout)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "discovery failed"})
		return
	}
	m.mu.Lock()
	m.devices = make(map[string]device, len(devs))
	for _, d := range devs {
		m.devices[d.ID] = d
	}
	m.mu.Unlock()

	sort.Slice(devs, func(i, j int) bool { return devs[i].Alias < devs[j].Alias })
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

// handleToggle turns a single device on or off. The device must have been seen
// in a prior discovery (so we know its current host) — the UI lists first.
func (m *Module) handleToggle(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	m.mu.RLock()
	d, ok := m.devices[id]
	m.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown device — refresh the device list"})
		return
	}

	var sendErr error
	if m.cloud != nil {
		sendErr = m.cloud.toggle(r.Context(), d, body.On)
	} else {
		_, sendErr = sendCmd(d.Host, onOffCmd(d.Kind, body.On), cmdTimeout)
	}
	if sendErr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "device did not respond"})
		return
	}

	d.On = body.On
	m.mu.Lock()
	m.devices[id] = d
	m.mu.Unlock()

	verb := "off"
	if body.On {
		verb = "on"
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "kasa device turned "+verb+": "+d.Alias)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "on": body.On})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// itoa3 is a tiny non-negative int formatter (avoids importing strconv for two
// small counts in the dashboard status string).
func itoa3(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
