// Command nexus is the single-binary Nexus server: a private, single-user
// personal dashboard. It binds to loopback only and is reached via a Cloudflare
// Tunnel that terminates TLS upstream.
package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"nexus/internal/audit"
	"nexus/internal/auth"
	"nexus/internal/claude"
	"nexus/internal/config"
	"nexus/internal/crypto"
	"nexus/internal/db"
	"nexus/internal/integrations"
	"nexus/internal/integrations/advisor"
	"nexus/internal/integrations/assistant"
	"nexus/internal/integrations/control"
	"nexus/internal/integrations/google"
	"nexus/internal/integrations/kasa"
	"nexus/internal/integrations/memgraph"
	"nexus/internal/integrations/networth"
	"nexus/internal/integrations/smartthings"
	"nexus/internal/integrations/terminal"
	"nexus/internal/mcp"
	"nexus/internal/memory"
	"nexus/internal/server"
)

func main() {
	// Subcommands run before config validation so `genkey` works on a fresh
	// checkout with no .env yet.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "genkey":
			genkey()
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}

	if err := run(); err != nil {
		log.Fatalf("nexus: %v", err)
	}
}

func run() error {
	// Load .env into the environment (does not overwrite existing vars).
	if err := config.LoadDotenv(".env"); err != nil {
		return fmt.Errorf("loading .env: %w", err)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	// Validate the master key against the crypto package up front so a bad key
	// fails at boot, not on first secret access. The cipher encrypts integration
	// secrets (e.g. Google's refresh token) at rest.
	cipher, err := crypto.New(cfg.MasterKey)
	if err != nil {
		return fmt.Errorf("master key: %w", err)
	}

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer database.Close()

	auditor := audit.New(database.DB)

	// Auth requires a configured relying party — fail clearly if unset, since a
	// passkey is bound to a specific RP ID.
	if err := cfg.RequireWebAuthn(); err != nil {
		return err
	}
	authSvc, err := auth.NewService(auth.Config{
		RPID:        cfg.RPID,
		Origin:      cfg.Origin,
		DisplayName: cfg.RPDisplayName,
		SetupToken:  cfg.SetupToken,
		ActionToken: cfg.ActionToken,
	}, auth.NewStore(database.DB), auditor)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}

	// Module registry. Modules self-register here; adding a module means adding
	// one Register call (plus its package) and nothing else.
	registry := integrations.NewRegistry()

	// Google (Gmail + Calendar). Only wired when OAuth client credentials are
	// configured; otherwise the dashboard runs without these cards. The refresh
	// token is stored encrypted at rest via the cipher.
	var oauthProvider server.OAuthProvider
	var googleSvc *google.Service
	if cfg.GoogleConfigured() {
		gsvc, err := google.New(google.Deps{
			DB:           database.DB,
			Cipher:       cipher,
			Audit:        auditor,
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.GoogleRedirect(),
		})
		if err != nil {
			return fmt.Errorf("google: %w", err)
		}
		// Load any previously stored token. A decrypt/parse failure here must not
		// stop boot — it just means the cards show a disconnected state.
		if err := gsvc.Load(context.Background()); err != nil {
			log.Printf("google: could not load stored token (will require reconnect): %v", err)
		}
		gsvc.RegisterModules(registry)
		oauthProvider = gsvc
		googleSvc = gsvc
		log.Print("google: Gmail + Calendar modules enabled")
	} else {
		log.Print("google: GOOGLE_CLIENT_ID/SECRET unset — Gmail/Calendar disabled")
	}

	// Claude + memory (Phase 4). The client is always built; when ANTHROPIC_API_KEY
	// is unset it reports unavailable and the assistant degrades gracefully (no
	// crash). The API key lives only here, server-side — never sent to the
	// frontend or written to the audit log.
	claudeClient := claude.New(cfg.AnthropicAPIKey, auditor)
	if claudeClient.Available() {
		log.Print("claude: assistant enabled (default " + claude.ModelDefault + ", escalate " + claude.ModelEscalate + ")")
	} else {
		log.Print("claude: ANTHROPIC_API_KEY unset — assistant runs in unavailable state")
	}
	memStore := memory.New(database.DB)

	// Net Worth (Phase 5). Equity prices use whichever of Finnhub/Twelve Data is
	// configured (crypto uses keyless CoinGecko); with neither, equity prices show
	// "–" rather than failing. Registered before the assistant so the morning
	// briefing can pull its one-line summary.
	nwModule := networth.New(networth.Deps{
		DB:            database.DB,
		Audit:         auditor,
		Cipher:        cipher,
		FinnhubKey:    cfg.FinnhubAPIKey,
		TwelveDataKey: cfg.TwelveDataAPIKey,
		Plaid: networth.PlaidDeps{
			ClientID: cfg.PlaidClientID,
			Secret:   cfg.PlaidSecret,
			Env:      cfg.PlaidEnv,
		},
	})
	registry.Register(nwModule)
	switch {
	case cfg.FinnhubAPIKey != "":
		log.Print("networth: enabled (equity prices via Finnhub, crypto via CoinGecko)")
	case cfg.TwelveDataAPIKey != "":
		log.Print("networth: enabled (equity prices via Twelve Data, crypto via CoinGecko)")
	default:
		log.Print("networth: enabled (no equity price key — equities show '–', crypto via CoinGecko)")
	}

	// The morning briefing pulls optional live context. Wire Google's summaries
	// when it's configured; net worth is always available.
	assistantDeps := assistant.Deps{
		Claude:          claudeClient,
		Memory:          memStore,
		Audit:           auditor,
		Owner:           cfg.RPDisplayName,
		NetWorthSummary: nwModule.NetWorthSummary,
	}
	if googleSvc != nil {
		assistantDeps.CalendarSummary = googleSvc.CalendarSummary
		assistantDeps.EmailSummary = googleSvc.EmailSummary
	}
	registry.Register(assistant.New(assistantDeps))

	// Advisor: a financial-advisor chat on the Claude subscription through the
	// Claude Code CLI (`claude -p`, never the API). Its MCP tools read money
	// through the net worth module, so valuation and pricing aren't duplicated.
	adv := advisor.New(advisor.Deps{
		DB:      database.DB,
		Audit:   auditor,
		SelfURL: fmt.Sprintf("http://127.0.0.1:%d", cfg.Port),
		Current: nwModule.Current,
		Quote:   nwModule.LiveQuote,
	})
	registry.Register(adv)

	// Claude Code terminal: interactive `claude` CLI in a PTY, streamed to the
	// browser. Always registered; the endpoints fail clearly when NEXUS_CC_BASE_DIR
	// is unset (the feature is opt-in and confined to that directory).
	registry.Register(terminal.New(terminal.Deps{
		BaseDir: cfg.CCBaseDir,
		SelfURL: fmt.Sprintf("http://127.0.0.1:%d", cfg.Port),
		Audit:   auditor,
	}))

	// Control: monitor/run processes & services via owner-defined shell commands
	// (Docker, the tunnel, Nexus itself). Same trust boundary as the terminal.
	registry.Register(control.New(control.Deps{DB: database.DB, Audit: auditor}))
	log.Print("control: process control module enabled")

	// Home: control TP-Link Kasa smart-home devices. Cloud control is gated behind
	// KASA_CLOUD=1 because TP-Link blocks the username/password cloud login when the
	// account has Two-Step Verification enabled (returns -23003 and emails a
	// security alert on every attempt). With cloud off we use local LAN discovery.
	// Same trust boundary as Control.
	cloudUser, cloudPass := "", ""
	if os.Getenv("KASA_CLOUD") == "1" {
		cloudUser, cloudPass = cfg.KasaUsername, cfg.KasaPassword
	}
	registry.Register(kasa.New(kasa.Deps{
		Audit:     auditor,
		CloudUser: cloudUser,
		CloudPass: cloudPass,
	}))
	if cloudUser != "" && cloudPass != "" {
		log.Print("kasa: home automation enabled (TP-Link cloud)")
	} else {
		log.Print("kasa: home automation enabled (local LAN discovery)")
	}

	// SmartThings: cloud control of devices linked into a SmartThings account (the
	// Home tab's backend when configured). OAuth, refresh token encrypted at rest —
	// reaches devices on any network and sidesteps Kasa's 2FA-blocked cloud login.
	var stProvider server.OAuthProvider
	if cfg.SmartThingsClientID != "" && cfg.SmartThingsClientSecret != "" {
		stSvc, err := smartthings.New(smartthings.Deps{
			DB:           database.DB,
			Cipher:       cipher,
			Audit:        auditor,
			ClientID:     cfg.SmartThingsClientID,
			ClientSecret: cfg.SmartThingsClientSecret,
			RedirectURL:  cfg.Origin + "/api/oauth/smartthings/callback",
		})
		if err != nil {
			return fmt.Errorf("smartthings: %w", err)
		}
		if err := stSvc.Load(context.Background()); err != nil {
			log.Printf("smartthings: could not load stored token (will require reconnect): %v", err)
		}
		registry.Register(stSvc)
		stProvider = stSvc
		log.Print("smartthings: home automation enabled (SmartThings cloud)")
	} else {
		log.Print("smartthings: SMARTTHINGS_CLIENT_ID/SECRET unset — SmartThings disabled")
	}

	// Memory graph: the mem MCP server's markdown vault as an Obsidian-style graph
	// (the single source of truth for long-term memory). NEXUS_MEMORY_VAULT
	// overrides the default location (~/memory-mcp/vault).
	registry.Register(memgraph.New(memgraph.Deps{
		VaultPath: os.Getenv("NEXUS_MEMORY_VAULT"),
	}))
	log.Print("memgraph: memory graph module enabled")
	if cfg.CCBaseDir != "" {
		log.Print("terminal: Claude Code terminal enabled (base " + cfg.CCBaseDir + ")")
	} else {
		log.Print("terminal: NEXUS_CC_BASE_DIR unset — terminal endpoints return a clear error until set")
	}

	// mcp.Calendar as a typed-nil *google.Service inside a non-nil interface would
	// compare != nil and defeat mcp.go's `h.cal == nil` gate, so only assign it
	// when Google is actually configured.
	var cal mcp.Calendar
	if googleSvc != nil {
		cal = googleSvc
	}
	srv := server.New(cfg, auditor, authSvc, registry, cal, oauthProvider, stProvider)

	// Loopback only — never 0.0.0.0. The tunnel reaches us on 127.0.0.1.
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", cfg.Port))
	httpSrv := server.NewHTTPServer(addr, srv)

	auditor.LogEvent(context.Background(), audit.EventServerStart, "nexus booted")

	// Graceful shutdown on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Periodic module jobs (e.g. the weekly memory summarizer) run until the
	// shutdown context is cancelled. Jobs first fire after one interval, so this
	// adds no startup work.
	go integrations.RunScheduler(ctx, registry)

	// One tiny prompt confirms the advisor's CLI bills the subscription, not an
	// API key; the ADVISOR tab shows a warning banner if it doesn't.
	go adv.RunSelfTest(ctx)

	errCh := make(chan error, 1)
	go func() {
		log.Printf("nexus listening on http://%s (loopback only)", addr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Print("nexus: shutting down")
		return server.Shutdown(httpSrv, 10*time.Second)
	}
}

// genkey prints a fresh base64 master key for NEXUS_MASTER_KEY.
func genkey() {
	key, err := crypto.NewKey()
	if err != nil {
		log.Fatalf("genkey: %v", err)
	}
	fmt.Println(base64.StdEncoding.EncodeToString(key))
}

func usage() {
	fmt.Print(`nexus — private personal dashboard

Usage:
  nexus            Start the server (reads .env, binds 127.0.0.1)
  nexus genkey     Print a fresh base64 32-byte NEXUS_MASTER_KEY
  nexus help       Show this help
`)
}
