// Package server wires HTTP routing, middleware, and the embedded frontend.
//
// In Phase 0 it serves a single embedded placeholder page plus a public health
// check. Later phases mount auth, the module registry, and the real React shell
// (built by Vite) behind this same router.
package server

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"nexus/internal/audit"
	"nexus/internal/auth"
	"nexus/internal/config"
	"nexus/internal/integrations"
	"nexus/internal/mcp"
	"nexus/web"
)

// OAuthProvider mounts OAuth routes that need special placement. The connect/
// disconnect actions sit behind the session like everything else, but the
// callback must be publicly reachable: an external identity provider redirects
// the browser to it cross-site, so the SameSite=Strict session cookie is not
// sent. The provider authenticates that callback via its own state token.
type OAuthProvider interface {
	MountProtected(r chi.Router) // session + CSRF (under /api)
	MountPublic(r chi.Router)    // public callback (under /api)
}

// Server holds shared dependencies for HTTP handlers.
type Server struct {
	cfg      *config.Config
	audit    *audit.Logger
	auth     *auth.Service
	registry *integrations.Registry
	cal      mcp.Calendar    // read-only calendar MCP tools; nil when Google isn't configured
	oauth    []OAuthProvider // OAuth integrations (Google, SmartThings, …); may be empty
	mux      http.Handler
}

// New constructs the server and its routes. cal may be nil (Google not
// configured), in which case the calendar_* MCP tools are omitted. Any number
// of OAuth providers may be passed (nil ones are ignored); with none, no OAuth
// routes are mounted.
func New(cfg *config.Config, auditor *audit.Logger, authSvc *auth.Service, registry *integrations.Registry, cal mcp.Calendar, oauth ...OAuthProvider) *Server {
	s := &Server{cfg: cfg, audit: auditor, auth: authSvc, registry: registry, cal: cal}
	for _, p := range oauth {
		if p != nil {
			s.oauth = append(s.oauth, p)
		}
	}
	s.mux = s.routes()
	return s
}

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()

	// NB: chi's middleware.RealIP is intentionally NOT used — it trusts
	// X-Forwarded-For / X-Real-IP unconditionally (IP-spoofing risk). Client IP
	// is derived explicitly from CF-Connecting-IP in the auth layer, which only
	// the Cloudflare Tunnel (the sole thing that can reach this loopback port)
	// can set.
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)

	// Remote MCP endpoint (/mcp/<token>) + its OAuth shim. Public: claude.ai
	// reaches it server-to-server from Anthropic's cloud (no session cookie), so
	// the secret path token is the gate — same model as the memory MCP server.
	// Only mounted when NEXUS_MCP_TOKEN is set (opt-in).
	if s.cfg.MCPToken != "" {
		mcp.New(s.cfg.Origin, s.cfg.MCPToken, s.registry, s.audit, s.cal).Mount(r)
	}

	// Public health check (no auth, used by tunnel/service probes).
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	// API surface. Auth ceremony routes are public (they mint sessions); the
	// gated registration routes self-404 once a passkey exists. Everything else
	// under /api requires a valid session + CSRF on writes.
	r.Route("/api", func(api chi.Router) {
		s.auth.Mount(api) // /api/auth/*

		// Public OAuth callback(s). These cannot require a session: the identity
		// provider redirects the browser cross-site (SameSite=Strict drops the
		// cookie); the provider validates its own state token instead.
		for _, p := range s.oauth {
			p.MountPublic(api)
		}

		// Modules may expose a token-gated public route (no session cookie), e.g.
		// the terminal's shell signal callback. Opt-in via a MountPublic method.
		for _, mod := range s.registry.Modules() {
			if pm, ok := mod.(interface{ MountPublic(chi.Router) }); ok {
				pm.MountPublic(api)
			}
		}

		api.Group(func(pr chi.Router) {
			pr.Use(s.auth.RequireSession)
			pr.Use(s.auth.RequireCSRF)

			// Session-protected OAuth actions (connect/disconnect).
			for _, p := range s.oauth {
				p.MountProtected(pr)
			}

			// Aggregated dashboard payload (greeting, ticker, module cards).
			pr.Get("/status", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
			})
			pr.Get("/dashboard", s.handleDashboard)

			// Each registered module self-mounts its routes under /api/<name>.
			// Adding a module to the registry is all that's needed for both its
			// card (via /dashboard) and its routes to appear — no edits here.
			for _, m := range s.registry.Modules() {
				pr.Route("/"+m.Name(), m.Routes)
			}
		})

		// Unknown /api paths are JSON 404s, never the SPA fallback.
		api.NotFound(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		})
	})

	// Embedded React/Vite frontend. Served publicly so the unauthenticated
	// login/enroll view can load; the dashboard's data lives behind /api and
	// requires a session. Everything not matched above falls through to the SPA
	// handler (client-side routing).
	r.Handle("/*", s.frontendHandler())

	return r
}

// frontendHandler serves the embedded Vite build, or a clear "build needed"
// message when no build is embedded (fresh checkout without `vite build`).
func (s *Server) frontendHandler() http.Handler {
	if !web.HasIndex() {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("frontend not built — run `npm --prefix web run build` then rebuild the binary"))
		})
	}
	dist, err := web.Dist()
	if err != nil {
		panic(err) // embedded FS is known-good at build time
	}
	return spaHandler(http.FS(dist))
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// spaHandler serves files from fsys, falling back to index.html for unknown
// paths so a client-side router can take over (Phase 2+).
func spaHandler(fsys http.FileSystem) http.HandlerFunc {
	fileServer := http.FileServer(fsys)
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := fsys.Open(r.URL.Path); err != nil && r.URL.Path != "/" {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	}
}

// securityHeaders applies conservative defaults for a private single-user app.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")

		// Tightened CSP for the real Vite build. The production bundle uses only
		// external, same-origin, hashed JS/CSS (no inline <script>/<style>, no
		// eval), and Vite asset inlining is disabled (assetsInlineLimit: 0) so
		// there are no data: URIs — hence every fetch source is 'self' and no
		// 'unsafe-inline'/'unsafe-eval'/nonce is required.
		//   - script-src 'self'  : hashed module scripts only
		//   - style-src  'self' 'unsafe-inline' : external stylesheet, plus the
		//                          <style> elements xterm.js injects at runtime for
		//                          terminal row metrics (it has no nonce option).
		//                          script-src stays strict 'self', so the XSS
		//                          (script-injection) vector remains closed.
		//   - connect-src 'self' : same-origin /api fetches + same-origin wss://
		//                          (the terminal WebSocket; 'self' covers it)
		//   - img/font-src 'self': self-hosted assets / system font stack
		//   - object/frame-src 'none', frame-ancestors 'none', base-uri 'self',
		//     form-action 'self' : lock down legacy/embedding/redirect vectors
		// Plaid Link (the free bank-linking widget on the Net Worth tab) is the one
		// exception to the all-'self' policy: its script loads from cdn.plaid.com,
		// it renders the bank-login flow in an iframe from cdn.plaid.com, and it
		// posts telemetry to the Plaid API. Those trusted first-party Plaid origins
		// are allowlisted; script-src otherwise stays strict 'self', so the XSS
		// vector stays closed.
		// The self-hosted Spline robot on the landing page (its .splinecode scene
		// and the @splinetool/runtime WASM are both served from 'self' — no calls
		// to spline.design) needs three scoped relaxations:
		//   - script-src 'wasm-unsafe-eval' : instantiate the WebGL runtime's WASM.
		//     NOT 'unsafe-eval' — plain eval/new-Function stays blocked, so the
		//     script-injection vector remains closed.
		//   - worker-src 'self' blob:       : the runtime may spawn a blob worker.
		//   - img-src blob:                 : textures decoded to blob URLs.
		h.Set("Content-Security-Policy",
			"default-src 'self'; "+
				"script-src 'self' 'wasm-unsafe-eval' https://cdn.plaid.com; "+
				"style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' blob:; "+
				"font-src 'self'; "+
				"connect-src 'self' https://cdn.plaid.com https://sandbox.plaid.com https://production.plaid.com; "+
				"worker-src 'self' blob:; "+
				"object-src 'none'; "+
				"frame-src https://cdn.plaid.com; "+
				"frame-ancestors 'none'; "+
				"base-uri 'self'; "+
				"form-action 'self'")

		// Force HTTPS for two years incl. subdomains. Cloudflare may also emit
		// this at the edge — duplicate/identical values are harmless. Browsers
		// ignore HSTS over plain http (e.g. local smoke tests), so this does
		// not interfere with http://localhost enrollment.
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")

		// Deny every powerful feature we don't use. WebAuthn's get() ceremony
		// (login/assertion) needs publickey-credentials-get; allow it for self
		// only. (Registration's create() is governed by browser policy, not a
		// Permissions-Policy token.)
		h.Set("Permissions-Policy",
			"accelerometer=(), ambient-light-sensor=(), autoplay=(), battery=(), "+
				"camera=(), display-capture=(), document-domain=(), encrypted-media=(), "+
				"fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), "+
				"microphone=(), midi=(), payment=(), usb=(), xr-spatial-tracking=(), "+
				"publickey-credentials-get=(self)")

		next.ServeHTTP(w, r)
	})
}

// NewHTTPServer returns an *http.Server configured with sane timeouts, bound by
// the caller to a loopback address only.
func NewHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// Shutdown gracefully stops srv within the given timeout.
func Shutdown(srv *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(ctx)
}
