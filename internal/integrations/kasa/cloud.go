package kasa

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TP-Link Kasa cloud control. The plugs hold a persistent connection to TP-Link's
// cloud, so we can reach them regardless of which subnet/router they're behind
// (the whole reason this exists: server on one LAN, plugs behind a second router).
// We log into the owner's TP-Link account, list devices, and relay the SAME local
// JSON commands (set_relay_state / get_sysinfo) through the cloud "passthrough".
//
// ponytail: token cached in memory, re-login on expiry. No refresh-token dance —
// TP-Link's login is cheap and the box is single-user.

const (
	cloudBase     = "https://wap.tplinkcloud.com"
	cloudAppType  = "Kasa_Android"
	tokenExpired  = -20651 // TP-Link error_code meaning "token expired" → re-login
	cloudHTTPTime = 10 * time.Second
)

type cloudClient struct {
	user, pass string
	uuid       string
	http       *http.Client

	mu    sync.Mutex
	token string
}

func newCloud(user, pass string) *cloudClient {
	return &cloudClient{
		user: user,
		pass: pass,
		uuid: randomUUID(),
		http: &http.Client{Timeout: cloudHTTPTime},
	}
}

// cloudResp is the envelope every TP-Link cloud call returns.
type cloudResp struct {
	ErrorCode int             `json:"error_code"`
	Msg       string          `json:"msg"`
	Result    json.RawMessage `json:"result"`
}

// post sends one cloud RPC. url already includes the ?token=… when authenticated.
func (c *cloudClient) post(ctx context.Context, url, method string, params any) (json.RawMessage, int, error) {
	payload, _ := json.Marshal(map[string]any{"method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var env cloudResp
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return nil, 0, err
	}
	if env.ErrorCode != 0 {
		return nil, env.ErrorCode, fmt.Errorf("tplink cloud: %s (code %d)", env.Msg, env.ErrorCode)
	}
	return env.Result, 0, nil
}

// login authenticates and caches the token.
func (c *cloudClient) login(ctx context.Context) error {
	res, _, err := c.post(ctx, cloudBase, "login", map[string]any{
		"appType":       cloudAppType,
		"cloudUserName": c.user,
		"cloudPassword": c.pass,
		"terminalUUID":  c.uuid,
	})
	if err != nil {
		return err
	}
	var r struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return err
	}
	if r.Token == "" {
		return errors.New("tplink cloud: empty token")
	}
	c.mu.Lock()
	c.token = r.Token
	c.mu.Unlock()
	return nil
}

// call makes an authenticated cloud RPC, logging in first if needed and retrying
// once on an expired token.
func (c *cloudClient) call(ctx context.Context, base, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	tok := c.token
	c.mu.Unlock()
	if tok == "" {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
		c.mu.Lock()
		tok = c.token
		c.mu.Unlock()
	}

	res, code, err := c.post(ctx, base+"/?token="+tok, method, params)
	if code == tokenExpired {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
		c.mu.Lock()
		tok = c.token
		c.mu.Unlock()
		res, _, err = c.post(ctx, base+"/?token="+tok, method, params)
	}
	return res, err
}

// cloudDevice is one entry from getDeviceList. AppServerURL is per-device — the
// regional server the passthrough must target.
type cloudDevice struct {
	DeviceID     string `json:"deviceId"`
	Alias        string `json:"alias"`
	DeviceModel  string `json:"deviceModel"`
	DeviceType   string `json:"deviceType"`
	Status       int    `json:"status"` // 1 = online
	AppServerURL string `json:"appServerUrl"`
}

// listDevices returns the account's devices with their current on/off state.
func (c *cloudClient) listDevices(ctx context.Context) ([]device, error) {
	res, err := c.call(ctx, cloudBase, "getDeviceList", map[string]any{})
	if err != nil {
		return nil, err
	}
	var r struct {
		DeviceList []cloudDevice `json:"deviceList"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, err
	}

	out := make([]device, 0, len(r.DeviceList))
	for _, cd := range r.DeviceList {
		kind := "plug"
		if strings.Contains(strings.ToUpper(cd.DeviceType), "BULB") {
			kind = "bulb"
		}
		d := device{
			ID:        cd.DeviceID,
			Alias:     cd.Alias,
			Model:     cd.DeviceModel,
			Kind:      kind,
			Host:      "cloud",
			AppServer: cd.AppServerURL,
		}
		if cd.Status == 1 {
			// Read live on/off via passthrough; offline devices stay off.
			if reply, err := c.passthrough(ctx, d, queryInfo); err == nil {
				var si sysinfo
				if json.Unmarshal([]byte(reply), &si) == nil {
					d.On = si.toDevice("cloud").On
				}
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// passthrough relays a local-protocol command string to a device through the
// cloud and returns the device's decrypted reply (responseData).
func (c *cloudClient) passthrough(ctx context.Context, d device, cmd string) (string, error) {
	base := d.AppServer
	if base == "" {
		base = cloudBase
	}
	res, err := c.call(ctx, base, "passthrough", map[string]any{
		"deviceId":    d.ID,
		"requestData": cmd,
	})
	if err != nil {
		return "", err
	}
	var r struct {
		ResponseData string `json:"responseData"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return "", err
	}
	return r.ResponseData, nil
}

// toggle turns a device on or off via the cloud.
func (c *cloudClient) toggle(ctx context.Context, d device, on bool) error {
	_, err := c.passthrough(ctx, d, onOffCmd(d.Kind, on))
	return err
}

func randomUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
