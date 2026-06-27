package smartthings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/integrations"
)

const stAPI = "https://api.smartthings.com/v1"

// device is one controllable device surfaced to the Home tab. The JSON shape
// matches what HomeView already renders (kind/host fill the sub-line).
type device struct {
	ID    string `json:"id"`
	Alias string `json:"alias"`
	Model string `json:"model"`
	Kind  string `json:"kind"`
	On    bool   `json:"on"`
	Host  string `json:"host"`
}

func (s *Service) Name() string { return "smartthings" }

func (s *Service) Routes(r chi.Router) {
	r.Get("/devices", s.handleList)
	r.Post("/devices/{id}/toggle", s.handleToggle)
}

// Data is a cheap, network-free card: just the connection state.
func (s *Service) Data(ctx context.Context) (any, error) {
	status := "disconnected"
	if s.mgr.state() == stateConnected {
		status = "connected"
	}
	return integrations.Card{Title: "Home", Label: "HOME", Status: status,
		Lines: []string{"SmartThings devices."}}, nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	if s.mgr.state() != stateConnected {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not connected"})
		return
	}
	devs, err := s.listDevices(r.Context())
	if err != nil {
		if errors.Is(err, errReconnect) || errors.Is(err, errNotConnected) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "not connected"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "could not list devices"})
		return
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].Alias < devs[j].Alias })
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

func (s *Service) handleToggle(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	cmd := "off"
	if body.On {
		cmd = "on"
	}
	if err := s.command(r.Context(), id, cmd); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "device did not respond"})
		return
	}
	s.audit.LogEvent(r.Context(), audit.EventStateChange, "smartthings device turned "+cmd+": "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "on": body.On})
}

// --- SmartThings REST client ---

// stCapability / stComponent / stDevice model the slice of GET /devices we need.
type stCapability struct {
	ID string `json:"id"`
}
type stComponent struct {
	Capabilities []stCapability `json:"capabilities"`
}
type stDevice struct {
	DeviceID   string        `json:"deviceId"`
	Label      string        `json:"label"`
	Name       string        `json:"name"`
	Components []stComponent `json:"components"`
}

func (d stDevice) hasSwitch() bool {
	for _, c := range d.Components {
		for _, cap := range c.Capabilities {
			if cap.ID == "switch" {
				return true
			}
		}
	}
	return false
}

// listDevices returns the account's switch-capable devices with current state.
func (s *Service) listDevices(ctx context.Context) ([]device, error) {
	var resp struct {
		Items []stDevice `json:"items"`
	}
	if err := s.apiGet(ctx, stAPI+"/devices", &resp); err != nil {
		return nil, err
	}

	var devs []device
	for _, it := range resp.Items {
		if !it.hasSwitch() {
			continue
		}
		alias := it.Label
		if alias == "" {
			alias = it.Name
		}
		devs = append(devs, device{ID: it.DeviceID, Alias: alias, Kind: "switch", Host: "smartthings"})
	}

	// Fetch each device's on/off state concurrently (a few devices, one GET each).
	var wg sync.WaitGroup
	for i := range devs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if on, err := s.switchState(ctx, devs[i].ID); err == nil {
				devs[i].On = on
			}
		}(i)
	}
	wg.Wait()
	return devs, nil
}

func (s *Service) switchState(ctx context.Context, id string) (bool, error) {
	var st struct {
		Switch struct {
			Value string `json:"value"`
		} `json:"switch"`
	}
	url := stAPI + "/devices/" + id + "/components/main/capabilities/switch/status"
	if err := s.apiGet(ctx, url, &st); err != nil {
		return false, err
	}
	return st.Switch.Value == "on", nil
}

// command sends an on/off switch command to a device.
func (s *Service) command(ctx context.Context, id, cmd string) error {
	body := map[string]any{"commands": []map[string]any{
		{"component": "main", "capability": "switch", "command": cmd},
	}}
	return s.apiPost(ctx, stAPI+"/devices/"+id+"/commands", body)
}

// apiGet performs a bearer-authed GET and decodes JSON into out.
func (s *Service) apiGet(ctx context.Context, url string, out any) error {
	tok, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("smartthings api: " + resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// apiPost performs a bearer-authed JSON POST (response body ignored).
func (s *Service) apiPost(ctx context.Context, url string, payload any) error {
	tok, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	blob, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(blob))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("smartthings api: " + resp.Status)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
