// Package app wires Pastefy together: settings, database, the router with its middleware, the background timers
// and the web app.
package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/files"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/session"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// App is the running server's shared state.
type App struct {
	Cfg      *config.Config
	DB       *store.DB
	Store    *store.Store
	Router   *httpx.Router
	Files    *files.Storage
	Sessions *session.Policy

	LoginRequired            bool
	LoginRequiredForRead     bool
	LoginRequiredForCreate   bool
	PublicPastesEnabled      bool
	LocalAuthEnabled         bool
	LocalRegistrationEnabled bool
	AnonymousTagEditing      bool
	// PasteMaxSize is PASTEFY_PASTE_MAX_SIZE in bytes: the largest text paste (0: no limit).
	PasteMaxSize int64

	// Filled in by the feature packages while they register.

	// OAuthProviders lists the names of the configured OAuth providers (google, microsoft, github, ...).
	OAuthProviders []string
	// MailEnabled reports whether password reset emails can be sent (SMTP configured).
	MailEnabled func() bool
	// AIEnabled and AnalyticsEnabled report the optional features (shown in /api/v2/app/info).
	AIEnabled        bool
	AnalyticsEnabled bool
	// ElasticEnabled reports whether Elasticsearch is configured.
	ElasticEnabled bool
	// CountIndexedPastes returns how many pastes Elasticsearch holds (nil when Elasticsearch is off).
	CountIndexedPastes func() (int64, error)
	// AI and Analytics are nil when the feature is off.
	AI        AIService
	Analytics Analytics

	// HomeHTML is index.html with the custom header and body and the plugin list filled in ("" when the web app
	// isn't built in).
	HomeHTML string

	mu          sync.Mutex
	minutely    []func()
	onStart     []func(ctx context.Context)
	beforeServe []func()
}

// New loads the settings and connects to the database. It doesn't start anything.
func New(cfg *config.Config) (*App, error) {
	a := &App{Cfg: cfg, Router: httpx.NewRouter()}
	a.LoginRequired = cfg.Bool("pastefy.loginrequired", false)
	a.LoginRequiredForCreate = a.LoginRequired || cfg.Bool("pastefy.loginrequired.create", false)
	// Reading needs a sign-in only with PASTEFY_LOGIN_REQUIRED (the separate PASTEFY_LOGIN_REQUIRED_READ was removed)
	a.LoginRequiredForRead = a.LoginRequired
	a.PublicPastesEnabled = cfg.Bool("pastefy.publicpastes", true)
	a.LocalAuthEnabled = cfg.Bool("pastefy.localauth", true)
	a.LocalRegistrationEnabled = a.LocalAuthEnabled && cfg.Bool("pastefy.localauth.registration", true)
	// Off by default: only signed-in users may edit tags on public pastes
	a.AnonymousTagEditing = cfg.Bool("pastefy.tags.anonymousediting", false)

	uploadMax := cfg.Get("pastefy.upload.maxsize", "10MB")
	max := config.ParseSize(uploadMax)
	if max < 0 {
		log.Printf("CONFIG ERROR: PASTEFY_UPLOAD_MAX_SIZE=%q isn't valid (expected a size such as 10MB, 512KB, 1GB or a number of bytes (0 turns uploads off)). Using the default instead: 10MB.", uploadMax)
		max = config.DefaultUploadMaxSize
	}
	a.Files = files.New(cfg.Get("pastefy.upload.dir", "uploads"), max)

	pasteMax := cfg.Get("pastefy.paste.maxsize", "10MB")
	a.PasteMaxSize = config.ParseSize(pasteMax)
	if a.PasteMaxSize < 0 {
		a.PasteMaxSize = 10 << 20
	}

	if bad := httpx.SetTrustedProxies(cfg.Get("pastefy.trustedproxies", "")); len(bad) > 0 {
		log.Printf("CONFIG ERROR: PASTEFY_TRUSTED_PROXIES has entries that aren't IP addresses or CIDR ranges: %s. They are ignored.", strings.Join(bad, ", "))
	}
	if httpx.HasTrustedProxies() {
		log.Println("CLIENT ADDRESSES: read from X-Forwarded-For on connections from PASTEFY_TRUSTED_PROXIES")
	}

	db, err := store.Open(cfg)
	if err != nil {
		return nil, err
	}
	a.DB = db
	a.Store = store.New(db)
	a.Store.Files = a.Files
	a.Store.MinioThreshold = cfg.Int("minio.pastesize.threshold", -1)
	a.Sessions = session.FromConfig(cfg, a.Store)
	return a, nil
}

// Migrate creates or updates the tables when PASTEFY_AUTOMIGRATE isn't false.
func (a *App) Migrate(force bool) error {
	if !force && !a.Cfg.Bool("pastefy.automigrate", true) {
		return nil
	}
	return a.DB.Migrate()
}

// PasswordResetEnabled reports whether local accounts can reset their password by email.
func (a *App) PasswordResetEnabled() bool {
	return a.LocalAuthEnabled && a.MailEnabled != nil && a.MailEnabled()
}

// DevMode is PASTEFY_DEV.
func (a *App) DevMode() bool { return a.Cfg.Bool("pastefy.dev", false) }

// EveryMinute adds a task to the minutely timer (expired pastes and ended sessions are removed there too).
func (a *App) EveryMinute(f func()) {
	a.mu.Lock()
	a.minutely = append(a.minutely, f)
	a.mu.Unlock()
}

// OnStart adds a background loop that starts with the server and stops when ctx ends.
func (a *App) OnStart(f func(ctx context.Context)) {
	a.mu.Lock()
	a.onStart = append(a.onStart, f)
	a.mu.Unlock()
}

// SetupMiddleware registers the named middleware and the per-request interceptors (CORS, sign-in check). Call it
// before any routes are added.
func (a *App) SetupMiddleware() {
	r := a.Router
	if origin, ok := a.Cfg.Lookup("http.server.cors"); ok {
		r.Intercept(func(c *httpx.Ctx) bool {
			c.SetHeader("Access-Control-Allow-Origin", origin)
			if c.R.Method == http.MethodOptions {
				c.SetHeader("Access-Control-Allow-Headers", "*")
				c.SetHeader("Access-Control-Allow-Methods", "*")
				return true
			}
			return false
		})
	}
	// Request bodies are read into memory, so ones larger than any paste or upload could be are refused unread
	r.Intercept(a.checkBodySize)
	r.Intercept(a.authenticate)

	r.Middleware("auth", func(c *httpx.Ctx) error {
		if c.User == nil {
			return httpx.Authentication()
		}
		return nil
	})
	r.Middleware("admin", func(c *httpx.Ctx) error {
		if c.User == nil {
			return httpx.Authentication()
		}
		if c.User.UserType() != store.UserTypeAdmin {
			return httpx.PermissionsDenied()
		}
		return nil
	})
	r.Middleware("blocked-check", func(c *httpx.Ctx) error {
		if c.User != nil && c.User.UserType() == store.UserTypeBlocked {
			return httpx.Blocked()
		}
		return nil
	})
	r.Middleware("awaiting-access-check", func(c *httpx.Ctx) error {
		if c.User != nil && c.User.UserType() == store.UserTypeAwaitingAccess {
			return httpx.AwaitingAccess()
		}
		return nil
	})
	r.Middleware("auth-login-required-read", func(c *httpx.Ctx) error {
		if !a.CanReadSignedIn(c) {
			return httpx.Authentication()
		}
		return nil
	})
	r.Middleware("auth-login-required-create", func(c *httpx.Ctx) error {
		if a.LoginRequiredForCreate && (c.User == nil || !c.User.RoleCheck()) {
			return httpx.Authentication()
		}
		return nil
	})
	r.Middleware("local-auth-enabled", func(c *httpx.Ctx) error {
		if !a.LocalAuthEnabled {
			return httpx.FeatureDisabled()
		}
		return nil
	})
	r.Middleware("local-registration-enabled", func(c *httpx.Ctx) error {
		if !a.LocalRegistrationEnabled {
			return httpx.FeatureDisabled()
		}
		return nil
	})
	r.Middleware("password-reset-enabled", func(c *httpx.Ctx) error {
		if !a.PasswordResetEnabled() {
			return httpx.FeatureDisabled()
		}
		return nil
	})
	r.Middleware("public-pastes-endpoint", func(c *httpx.Ctx) error {
		if !a.PublicPastesEnabled {
			return httpx.FeatureDisabled()
		}
		// With PASTEFY_LOGIN_REQUIRED, the public lists (Explore, tags, profiles) need sign-in like a paste does
		if !a.CanReadSignedIn(c) {
			return httpx.Authentication()
		}
		return nil
	})
	if a.Cfg.Has("ratelimiter.millis") {
		rl := httpx.NewRateLimiter(time.Duration(a.Cfg.Int("ratelimiter.millis", 5000))*time.Millisecond, a.Cfg.Int("ratelimiter.limit", 5))
		r.Middleware("rate-limiter", rl.Middleware)
	} else {
		r.Middleware("rate-limiter", func(c *httpx.Ctx) error { return nil })
	}
	r.Middleware("image-rate-limiter", httpx.NewRateLimiter(5*time.Second, 3).Middleware)
}

// authenticate finds the signed-in user from the x-auth-key header, a Bearer token or Basic auth (the password part).
func (a *App) authenticate(c *httpx.Ctx) bool {
	c.SetHeader("Server", "InteraApps-Pastefy")
	token := c.Header("X-Auth-Key")
	if auth := c.Header("Authorization"); auth != "" {
		if strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimPrefix(auth, "Bearer ")
		} else if strings.HasPrefix(auth, "Basic ") {
			// Malformed Base64 reads as signed out (the Java server answered 500 before 7.0.0)
			if raw, ok := decodeBasic(auth[6:]); ok {
				// Like Java's split(":"), which drops trailing empty parts
				parts := strings.Split(raw, ":")
				for len(parts) > 0 && parts[len(parts)-1] == "" {
					parts = parts[:len(parts)-1]
				}
				if len(parts) == 2 {
					token = parts[1]
				}
			}
		}
	}
	if token == "" {
		return false
	}
	key := a.Store.AuthKeyByKey(token)
	// Browser sessions end after their idle or absolute limit (see the session package)
	if key != nil && !a.Sessions.Check(key) {
		key = nil
	}
	if key != nil && (len(a.OAuthProviders) > 0 || a.LocalAuthEnabled) {
		if u := a.Store.UserByID(store.Deref(key.UserID)); u != nil {
			c.User = u
			c.AuthKey = key
		}
	}
	return false
}

// decodeBasic decodes Basic auth credentials as Java's Base64 decoder does: surrounding spaces are ignored and the
// "=" padding may be left off.
func decodeBasic(s string) (string, bool) {
	s = strings.TrimSpace(s)
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil && !strings.Contains(s, "=") {
		raw, err = base64.RawStdEncoding.DecodeString(s)
	}
	return string(raw), err == nil
}

// positiveInt reads a whole-number query parameter of at least 1; a missing or blank one is fallback, anything else
// is a 400.
func positiveInt(c *httpx.Ctx, name string, fallback int) (int, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n < 1 {
		return 0, httpx.Errorf(400, "'%s' must be a whole number of at least 1", name)
	}
	return int(n), nil
}

// Pagination applies page (from 1) and page_limit (default 10, at most PASTEFY_PAGINATION_PAGE_LIMIT when set) and
// sets the PAGINATION_LIMIT and PAGINATION_PAGE headers. It returns the LIMIT and OFFSET values. A page or page_limit
// that isn't a whole number of at least 1 is a 400, as in the Java server.
func (a *App) Pagination(c *httpx.Ctx) (limit, offset int, err error) {
	page, err := positiveInt(c, "page", 1)
	if err != nil {
		return 0, 0, err
	}
	page--
	limit, err = positiveInt(c, "page_limit", 10)
	if err != nil {
		return 0, 0, err
	}
	if a.Cfg.Has("pastefy.paginaton.pagelimit") {
		if cl := a.Cfg.Int("pastefy.paginaton.pagelimit", 50); limit > cl {
			limit = cl
		}
	}
	c.SetHeader("PAGINATION_LIMIT", strconv.Itoa(limit))
	c.SetHeader("PAGINATION_PAGE", strconv.Itoa(page))
	return limit, page * limit, nil
}

// ListParams reads the list query parameters (page, page_limit, search, sort, filters) for list endpoints.
func (a *App) ListParams(c *httpx.Ctx, defaultSort string) (store.ListParams, error) {
	p, err := store.ParseListParams(c.QueryValues(), a.Cfg.Int("pastefy.paginaton.pagelimit", 50), a.Cfg.Has("pastefy.paginaton.pagelimit"), defaultSort)
	if err != nil {
		return p, httpx.Validation(err.Error())
	}
	return p, nil
}

// Run starts the timers, the background loops and the HTTP server, and blocks until SIGINT or SIGTERM.
func (a *App) Run() error {
	port := a.Cfg.Int("http.server.port", 80)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a.mu.Lock()
	starters := append([]func(context.Context){}, a.onStart...)
	a.mu.Unlock()
	for _, f := range starters {
		go f(ctx)
	}
	go a.minuteLoop(ctx)

	srv := a.httpServer(defaultServerTimeouts)
	srv.Addr = ":" + strconv.Itoa(port)
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("can't listen on port %d: %w", port, err)
	}
	log.Printf("HTTP server started on port %d (up to %d requests at a time)", port, a.MaxConcurrentRequests())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(idleListener{Listener: ln, timeout: defaultServerTimeouts.Idle}) }()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		log.Printf("Shutting down")
		return srv.Shutdown(shutdown)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (a *App) minuteLoop(ctx context.Context) {
	run := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("minutely task failed: %v", r)
			}
		}()
		a.Store.DeleteExpiredPastes()
		a.Sessions.Purge()
		a.Files.PurgeStale()
		a.mu.Lock()
		tasks := append([]func(){}, a.minutely...)
		a.mu.Unlock()
		for _, t := range tasks {
			t()
		}
	}
	run()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// CanReadSignedIn is false when PASTEFY_LOGIN_REQUIRED is on and the request has no signed-in user allowed in
// (signed out, blocked or waiting for access).
func (a *App) CanReadSignedIn(c *httpx.Ctx) bool {
	if !a.LoginRequiredForRead {
		return true
	}
	return c.User != nil && c.User.RoleCheck()
}
