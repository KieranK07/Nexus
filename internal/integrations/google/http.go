package google

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxErrBody bounds how much of a non-2xx response body we read into an error
// string (kept small; never written to the audit trail).
const maxErrBody = 2048

// writeJSON writes v as a JSON response with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// apiGet performs an authenticated GET against a Google API and decodes the JSON
// body into out. The access token is obtained (and refreshed if needed) via the
// manager, so a not-connected/reconnect state surfaces as errNotConnected /
// errReconnect rather than an HTTP call.
func (s *Service) apiGet(ctx context.Context, endpoint string, out any) error {
	token, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return s.do(req, out)
}

// apiPostJSON performs an authenticated POST with a JSON body and optionally
// decodes the JSON response into out (out may be nil).
func (s *Service) apiPostJSON(ctx context.Context, endpoint string, body, out any) error {
	token, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	blob, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(blob))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return s.do(req, out)
}

// apiPatch performs an authenticated PATCH with a JSON body and optionally
// decodes the JSON response into out (out may be nil).
func (s *Service) apiPatch(ctx context.Context, endpoint string, body, out any) error {
	token, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	blob, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(blob))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return s.do(req, out)
}

// apiDelete performs an authenticated DELETE and discards the response body.
func (s *Service) apiDelete(ctx context.Context, endpoint string) error {
	token, err := s.mgr.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return s.do(req, nil)
}

// do executes req and decodes a successful JSON response into out. Non-2xx
// responses become errors; callers treat these as transient and skip+log.
func (s *Service) do(req *http.Request, out any) error {
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
		return fmt.Errorf("google api %s: %s", resp.Status, strings.TrimSpace(string(snippet)))
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// postForm posts application/x-www-form-urlencoded values and discards the body.
// Used for the token-revocation endpoint, which needs no auth header.
func postForm(ctx context.Context, endpoint string, form map[string]string) error {
	vals := url.Values{}
	for k, v := range form {
		vals.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(vals.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}
