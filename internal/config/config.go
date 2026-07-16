// Package config loads and validates Nexus configuration from the environment.
//
// Real secret values come from the process environment (populated from a local
// .env file via LoadDotenv). Nothing here ever hard-codes a secret. When a
// value that is required for the current phase is missing, Validate returns an
// error naming the exact variable and where to obtain it.
package config

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds all runtime settings for the Nexus server.
type Config struct {
	// Core server
	Port   int    // NEXUS_PORT (loopback only)
	DBPath string // NEXUS_DB_PATH

	// Crypto: 32-byte AES-GCM master key, base64-encoded (NEXUS_MASTER_KEY)
	MasterKey []byte

	// Auth tokens (used by later phases; validated lazily)
	SetupToken  string // NEXUS_SETUP_TOKEN  (one-time WebAuthn enrollment)
	ActionToken string // NEXUS_ACTION_TOKEN (bearer for /api/action/ask)

	// MCPToken gates the remote MCP endpoint (/mcp/<token>). It is the secret in
	// the URL path — the whole gate, same as the personal memory MCP server. Unset
	// = the MCP endpoint is not mounted (opt-in).
	MCPToken string // NEXUS_MCP_TOKEN

	// WebAuthn relying-party identity. RPID is the effective domain (e.g.
	// dash.example.com or localhost); Origin is the full scheme+host the
	// browser sends (e.g. https://dash.example.com or http://localhost:8765).
	RPID          string // NEXUS_RP_ID
	Origin        string // NEXUS_ORIGIN
	RPDisplayName string // NEXUS_RP_DISPLAY_NAME

	// External integrations (validated by the phase that needs them)
	AnthropicAPIKey    string // ANTHROPIC_API_KEY
	GoogleClientID     string // GOOGLE_CLIENT_ID
	GoogleClientSecret string // GOOGLE_CLIENT_SECRET
	FinnhubAPIKey      string // FINNHUB_API_KEY
	TwelveDataAPIKey   string // TWELVEDATA_API_KEY

	// Plaid bank aggregation (free Trial plan). ClientID + Secret come from the
	// Plaid dashboard (dashboard.plaid.com/developers/keys). Env is
	// sandbox|production ("sandbox" = fake test banks; "production" = real data on
	// the free Trial). All unset = the Net Worth "Linked accounts" panel stays in
	// its not-configured state.
	PlaidClientID string // PLAID_CLIENT_ID
	PlaidSecret   string // PLAID_SECRET
	PlaidEnv      string // PLAID_ENV

	// TP-Link Kasa cloud account. When set, the Home module controls Kasa devices
	// via the TP-Link cloud (works across subnets / behind a second router) instead
	// of local LAN discovery. Unset = local-only.
	KasaUsername string // KASA_USERNAME
	KasaPassword string // KASA_PASSWORD

	// SmartThings OAuth client (an OAuth-In SmartApp). When both are set, the Home
	// tab controls devices through the SmartThings cloud API — reaches devices on
	// any network and survives via refresh tokens (no 2FA wall like Kasa cloud).
	SmartThingsClientID     string // SMARTTHINGS_CLIENT_ID
	SmartThingsClientSecret string // SMARTTHINGS_CLIENT_SECRET

	// Claude Code terminal: allowlisted base directory. Session working
	// directories and folder browsing are confined to this path. When unset the
	// terminal endpoints fail clearly (the feature is opt-in).
	CCBaseDir string // NEXUS_CC_BASE_DIR
}

// Load reads configuration from the environment and applies defaults. It then
// runs Validate for the requirements that apply to every phase. Phase-specific
// requirements (Google, Anthropic, price providers) are checked by their own
// modules so the server can still boot before those are configured.
func Load() (*Config, error) {
	c := &Config{
		Port:                    envInt("NEXUS_PORT", 8765),
		DBPath:                  envStr("NEXUS_DB_PATH", "nexus.db"),
		SetupToken:              os.Getenv("NEXUS_SETUP_TOKEN"),
		ActionToken:             os.Getenv("NEXUS_ACTION_TOKEN"),
		MCPToken:                os.Getenv("NEXUS_MCP_TOKEN"),
		RPID:                    os.Getenv("NEXUS_RP_ID"),
		Origin:                  os.Getenv("NEXUS_ORIGIN"),
		RPDisplayName:           envStr("NEXUS_RP_DISPLAY_NAME", "Nexus"),
		AnthropicAPIKey:         os.Getenv("ANTHROPIC_API_KEY"),
		GoogleClientID:          os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret:      os.Getenv("GOOGLE_CLIENT_SECRET"),
		FinnhubAPIKey:           os.Getenv("FINNHUB_API_KEY"),
		TwelveDataAPIKey:        os.Getenv("TWELVEDATA_API_KEY"),
		PlaidClientID:           os.Getenv("PLAID_CLIENT_ID"),
		PlaidSecret:             os.Getenv("PLAID_SECRET"),
		PlaidEnv:                envStr("PLAID_ENV", "sandbox"),
		KasaUsername:            os.Getenv("KASA_USERNAME"),
		KasaPassword:            os.Getenv("KASA_PASSWORD"),
		SmartThingsClientID:     os.Getenv("SMARTTHINGS_CLIENT_ID"),
		SmartThingsClientSecret: os.Getenv("SMARTTHINGS_CLIENT_SECRET"),
		CCBaseDir:               os.Getenv("NEXUS_CC_BASE_DIR"),
	}

	if raw := os.Getenv("NEXUS_MASTER_KEY"); raw != "" {
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("NEXUS_MASTER_KEY is not valid base64: %w", err)
		}
		c.MasterKey = key
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate checks the requirements that apply to every phase (server + crypto).
func (c *Config) Validate() error {
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("NEXUS_PORT must be 1-65535, got %d", c.Port)
	}
	if len(c.MasterKey) == 0 {
		return errors.New("NEXUS_MASTER_KEY is required. Generate one with: go run ./cmd/nexus genkey  then put it in .env")
	}
	if len(c.MasterKey) != 32 {
		return fmt.Errorf("NEXUS_MASTER_KEY must decode to 32 bytes (AES-256), got %d. Regenerate with: go run ./cmd/nexus genkey", len(c.MasterKey))
	}
	return nil
}

// RequireWebAuthn validates the relying-party identity needed for passkey auth.
// There is intentionally no default: a credential is bound to a specific RP ID,
// so we must not silently fall back to localhost (that credential would be
// useless on dash.example.com). For a throwaway local enrollment, set
// NEXUS_RP_ID=localhost and NEXUS_ORIGIN=http://localhost:<port> explicitly.
func (c *Config) RequireWebAuthn() error {
	var missing []string
	if c.RPID == "" {
		missing = append(missing, "NEXUS_RP_ID")
	}
	if c.Origin == "" {
		missing = append(missing, "NEXUS_ORIGIN")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing WebAuthn config: %s. Set NEXUS_RP_ID to your domain "+
			"(e.g. dash.example.com) and NEXUS_ORIGIN to its full origin "+
			"(e.g. https://dash.example.com). For local smoke tests use "+
			"NEXUS_RP_ID=localhost and NEXUS_ORIGIN=http://localhost:%d", strings.Join(missing, ", "), c.Port)
	}
	return nil
}

// GoogleConfigured reports whether the Google OAuth client credentials are set.
// Google modules (Gmail, Calendar) are only registered when this is true.
func (c *Config) GoogleConfigured() bool {
	return c.GoogleClientID != "" && c.GoogleClientSecret != ""
}

// GoogleRedirect returns the OAuth redirect URI, derived from NEXUS_ORIGIN
// (origin + /api/oauth/google/callback) so it always matches the running host.
// This must exactly equal a redirect URI registered on the Google OAuth client.
func (c *Config) GoogleRedirect() string {
	return strings.TrimRight(c.Origin, "/") + "/api/oauth/google/callback"
}

// LoadDotenv reads KEY=VALUE pairs from path into the process environment.
// Existing environment variables are NOT overwritten. A missing file is not an
// error (the environment may already be populated, e.g. under a service).
func LoadDotenv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		// Strip optional surrounding quotes.
		if len(val) >= 2 && (val[0] == '"' && val[len(val)-1] == '"' || val[0] == '\'' && val[len(val)-1] == '\'') {
			val = val[1 : len(val)-1]
		}
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return sc.Err()
}

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
