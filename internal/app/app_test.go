package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return &buf
}

// newApp is testapp.New with uploads kept in the test's temporary folder.
func newApp(t *testing.T, settings map[string]string) *app.App {
	t.Helper()
	all := map[string]string{"pastefy.upload.dir": filepath.Join(t.TempDir(), "uploads")}
	for k, v := range settings {
		all[k] = v
	}
	return testapp.New(t, all)
}

type response struct {
	code   int
	header http.Header
	body   string
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(r.body), &v); err != nil {
		t.Fatalf("body isn't a JSON object: %q", r.body)
	}
	return v
}

func serve(h http.Handler, method, target string, header map[string]string) response {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return response{w.Code, w.Result().Header, w.Body.String()}
}

func TestNewReadsSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
		want     [7]bool // LoginRequired, ForRead, ForCreate, PublicPastes, LocalAuth, LocalRegistration, AnonymousTagEditing
	}{
		{"defaults", nil, [7]bool{false, false, false, true, true, true, false}},
		{"login required implies read and create", map[string]string{"pastefy.loginrequired": "true"}, [7]bool{true, true, true, true, true, true, false}},
		{"the removed read-only login setting has no effect", map[string]string{"pastefy.loginrequired.read": "true"}, [7]bool{false, false, false, true, true, true, false}},
		{"login required for create only", map[string]string{"pastefy.loginrequired.create": "true"}, [7]bool{false, false, true, true, true, true, false}},
		{"public pastes off", map[string]string{"pastefy.publicpastes": "false"}, [7]bool{false, false, false, false, true, true, false}},
		{"local auth off turns registration off", map[string]string{"pastefy.localauth": "false", "pastefy.localauth.registration": "true"}, [7]bool{false, false, false, true, false, false, false}},
		{"registration off", map[string]string{"pastefy.localauth.registration": "false"}, [7]bool{false, false, false, true, true, false, false}},
		{"anonymous tag editing on", map[string]string{"pastefy.tags.anonymousediting": "TRUE"}, [7]bool{false, false, false, true, true, true, true}},
		{"only true counts as true", map[string]string{"pastefy.loginrequired": "yes", "pastefy.publicpastes": "no"}, [7]bool{false, false, false, false, true, true, false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newApp(t, tt.settings)
			got := [7]bool{a.LoginRequired, a.LoginRequiredForRead, a.LoginRequiredForCreate, a.PublicPastesEnabled,
				a.LocalAuthEnabled, a.LocalRegistrationEnabled, a.AnonymousTagEditing}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
			if a.Router == nil || a.Store == nil || a.DB == nil || a.Sessions == nil || a.Files == nil || a.Store.Files != a.Files {
				t.Error("New left a part unset")
			}
		})
	}
}

func TestNewUploadsAndThreshold(t *testing.T) {
	tests := []struct {
		name    string
		size    string
		want    int64
		enabled bool
		logged  bool
	}{
		{"default", "", 10 << 20, true, false},
		{"custom", "512KB", 512 << 10, true, false},
		{"off", "0", 0, false, false},
		{"unreadable", "lots", config.DefaultUploadMaxSize, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := captureLog(t)
			settings := map[string]string{}
			if tt.size != "" {
				settings["pastefy.upload.maxsize"] = tt.size
			}
			a := newApp(t, settings)
			if a.Files.MaxSize() != tt.want || a.Files.Enabled() != tt.enabled {
				t.Errorf("max %d enabled %v, want %d %v", a.Files.MaxSize(), a.Files.Enabled(), tt.want, tt.enabled)
			}
			wantLine := `CONFIG ERROR: PASTEFY_UPLOAD_MAX_SIZE="lots" isn't valid`
			if got := strings.Contains(buf.String(), wantLine); got != tt.logged {
				t.Errorf("CONFIG ERROR logged = %v, want %v (%q)", got, tt.logged, buf.String())
			}
		})
	}
	if a := newApp(t, nil); a.Store.MinioThreshold != -1 {
		t.Errorf("default MinioThreshold %d", a.Store.MinioThreshold)
	}
	if a := newApp(t, map[string]string{"minio.pastesize.threshold": "2048"}); a.Store.MinioThreshold != 2048 {
		t.Errorf("MinioThreshold %d", a.Store.MinioThreshold)
	}
}

func TestNewDatabaseError(t *testing.T) {
	for _, driver := range []string{"", "postgres"} {
		cfg := config.New()
		if driver != "" {
			cfg.Set("database.driver", driver)
		}
		a, err := app.New(cfg)
		if err == nil || a != nil || !errors.Is(err, store.ErrUnknownDriver) {
			t.Errorf("driver %q: app %v, error %v", driver, a, err)
		}
	}
}

func TestMigrate(t *testing.T) {
	tableExists := func(a *app.App) bool {
		_, err := a.DB.Exec("SELECT 1 FROM `pastefy_users` LIMIT 1")
		return err == nil
	}
	tests := []struct {
		name        string
		automigrate string
		force       bool
		want        bool
	}{
		{"default migrates", "", false, true},
		{"automigrate true", "true", false, true},
		{"automigrate false skips", "false", false, false},
		{"force ignores automigrate false", "false", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New()
			cfg.Set("database.driver", "sqlite")
			cfg.Set("database.file", filepath.Join(t.TempDir(), "m.sqlite"))
			cfg.Set("pastefy.upload.dir", filepath.Join(t.TempDir(), "uploads"))
			if tt.automigrate != "" {
				cfg.Set("pastefy.automigrate", tt.automigrate)
			}
			a, err := app.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { a.DB.Close() })
			if err := a.Migrate(tt.force); err != nil {
				t.Fatal(err)
			}
			if got := tableExists(a); got != tt.want {
				t.Errorf("tables exist = %v, want %v", got, tt.want)
			}
			// Running it again is harmless
			if err := a.Migrate(tt.force); err != nil {
				t.Errorf("second migration: %v", err)
			}
		})
	}
}

func TestPasswordResetEnabledAndDevMode(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	tests := []struct {
		name      string
		localAuth bool
		mail      func() bool
		want      bool
	}{
		{"no mail", true, nil, false},
		{"mail off", true, no, false},
		{"mail on", true, yes, true},
		{"mail on, local auth off", false, yes, false},
	}
	for _, tt := range tests {
		a := &app.App{LocalAuthEnabled: tt.localAuth, MailEnabled: tt.mail}
		if got := a.PasswordResetEnabled(); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
	for v, want := range map[string]bool{"": false, "true": true, "false": false, "1": false} {
		cfg := config.New()
		if v != "" {
			cfg.Set("pastefy.dev", v)
		}
		if got := (&app.App{Cfg: cfg}).DevMode(); got != want {
			t.Errorf("PASTEFY_DEV=%q: DevMode %v, want %v", v, got, want)
		}
	}
}

func TestCommands(t *testing.T) {
	ran := ""
	app.AddCommand(app.Command{Name: "zz-test-second", Description: "Second test command", Run: func(a *app.App, args []string) int {
		ran = strings.Join(args, ",")
		return 3
	}})
	app.AddCommand(app.Command{Name: "zz-test-first", Description: "First test command"})
	// Registering a name again replaces it
	app.AddCommand(app.Command{Name: "zz-test-first", Description: "First test command, replaced"})

	c, ok := app.LookupCommand("zz-test-second")
	if !ok || c.Description != "Second test command" {
		t.Fatalf("lookup: %v %+v", ok, c)
	}
	if code := c.Run(nil, []string{"a", "b"}); code != 3 || ran != "a,b" {
		t.Errorf("run: %d %q", code, ran)
	}
	if _, ok := app.LookupCommand("zz-test-missing"); ok {
		t.Error("missing command found")
	}

	var buf bytes.Buffer
	app.Usage(&buf)
	out := buf.String()
	for _, line := range []string{
		"Usage: pastefy [-hV] [COMMAND]\n",
		"Command line interface for Pastefy\n",
		"  -h, --help      Show this help message and exit.\n",
		"  -V, --version   Print version information and exit.\n",
		"Commands:\n",
		"  zz-test-first        First test command, replaced\n",
		"  zz-test-second       Second test command\n",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("usage has no line %q:\n%s", line, out)
		}
	}
	if strings.Index(out, "zz-test-first") > strings.Index(out, "zz-test-second") {
		t.Errorf("commands aren't sorted:\n%s", out)
	}
	if strings.Count(out, "zz-test-first") != 1 {
		t.Errorf("replaced command listed twice:\n%s", out)
	}
	if !strings.HasPrefix(out, "Usage: pastefy") {
		t.Errorf("usage doesn't start with the usage line:\n%s", out)
	}
}

func TestBeforeServe(t *testing.T) {
	a := &app.App{}
	a.RunBeforeServe() // nothing registered
	var order []int
	for i := 1; i <= 3; i++ {
		a.BeforeServe(func() { order = append(order, i) })
	}
	a.RunBeforeServe()
	if len(order) != 3 || order[0] != 1 || order[1] != 2 || order[2] != 3 {
		t.Errorf("order %v", order)
	}
	// A step added while the steps run is kept for the next run, not run now
	a2 := &app.App{}
	count := 0
	a2.BeforeServe(func() {
		count++
		if count == 1 {
			a2.BeforeServe(func() { count += 10 })
		}
	})
	a2.RunBeforeServe()
	if count != 1 {
		t.Errorf("after first run count %d, want 1", count)
	}
	a2.RunBeforeServe()
	if count != 12 {
		t.Errorf("after second run count %d, want 12", count)
	}
}

func TestRunStartsLoopsAndStopsOnListenError(t *testing.T) {
	captureLog(t)
	a := newApp(t, map[string]string{"http.server.port": "-1"})
	started := make(chan struct{})
	stopped := make(chan struct{})
	minutely := make(chan struct{}, 1)
	a.OnStart(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(stopped)
	})
	a.EveryMinute(func() {
		select {
		case minutely <- struct{}{}:
		default:
		}
	})
	err := a.Run()
	if err == nil || !strings.Contains(err.Error(), "can't listen on port -1") {
		t.Fatalf("Run() = %v", err)
	}
	for name, ch := range map[string]chan struct{}{"OnStart loop": started, "OnStart loop stop": stopped, "minutely tasks": minutely} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s didn't run", name)
		}
	}
}

func TestPagination(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		pageLimit  string // PASTEFY_PAGINATION_PAGE_LIMIT ("" when unset)
		code       int
		limit      int
		offset     int
		headerPage string
		message    string
	}{
		{"defaults", "", "", 200, 10, 0, "0", ""},
		{"page 3", "?page=3", "", 200, 10, 20, "2", ""},
		{"page and limit", "?page=2&page_limit=25", "", 200, 25, 25, "1", ""},
		{"limit without a configured maximum", "?page_limit=500", "", 200, 500, 0, "0", ""},
		{"configured maximum", "?page_limit=500", "20", 200, 20, 0, "0", ""},
		{"under the configured maximum", "?page_limit=5&page=2", "20", 200, 5, 5, "1", ""},
		{"blank values use the defaults", "?page=&page_limit=%20", "", 200, 10, 0, "0", ""},
		{"spaces around a number", "?page=%202%20", "", 200, 10, 10, "1", ""},
		// As in the Java server's RequestHelper.positiveInt: anything but a whole number of at least 1 is a 400
		{"page 0", "?page=0", "", 400, 0, 0, "", "'page' must be a whole number of at least 1"},
		{"negative page", "?page=-4", "", 400, 0, 0, "", "'page' must be a whole number of at least 1"},
		{"limit 0", "?page_limit=0", "", 400, 0, 0, "", "'page_limit' must be a whole number of at least 1"},
		{"negative limit", "?page_limit=-5&page=3", "", 400, 0, 0, "", "'page_limit' must be a whole number of at least 1"},
		{"page not a number", "?page=two", "", 400, 0, 0, "", "'page' must be a whole number of at least 1"},
		{"page not a whole number", "?page=1.5", "", 400, 0, 0, "", "'page' must be a whole number of at least 1"},
		{"limit not a number", "?page_limit=ten", "", 400, 0, 0, "", "'page_limit' must be a whole number of at least 1"},
		{"limit too large for an int", "?page_limit=99999999999", "", 400, 0, 0, "", "'page_limit' must be a whole number of at least 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New()
			if tt.pageLimit != "" {
				cfg.Set("pastefy.paginaton.pagelimit", tt.pageLimit)
			}
			a := &app.App{Cfg: cfg, Router: httpx.NewRouter()}
			a.Router.Get("/list", func(c *httpx.Ctx) (any, error) {
				limit, offset, err := a.Pagination(c)
				if err != nil {
					return nil, err
				}
				return map[string]int{"limit": limit, "offset": offset}, nil
			})
			r := serve(a.Router, "GET", "/list"+tt.query, nil)
			if r.code != tt.code {
				t.Fatalf("status %d, want %d (%s)", r.code, tt.code, r.body)
			}
			v := r.json(t)
			if tt.code != 200 {
				if v["exception"] != "HTTPException" || v["message"] != tt.message {
					t.Errorf("error %v", v)
				}
				return
			}
			if int(v["limit"].(float64)) != tt.limit || int(v["offset"].(float64)) != tt.offset {
				t.Errorf("limit %v offset %v, want %d %d", v["limit"], v["offset"], tt.limit, tt.offset)
			}
			if r.header.Get("PAGINATION_LIMIT") != itoa(tt.limit) || r.header.Get("PAGINATION_PAGE") != tt.headerPage {
				t.Errorf("headers %v", r.header)
			}
		})
	}
}

func TestListParams(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		pageLimit string
		code      int
		check     func(p store.ListParams) bool
	}{
		{"defaults", "", "", 200, func(p store.ListParams) bool {
			return p.Page == 1 && p.PageLimit == 50 && p.Sort == "-created_at" && p.Search == "" && len(p.Filters) == 0
		}},
		{"values", "?page=2&page_limit=7&search=go&sort=%2Btitle", "", 200, func(p store.ListParams) bool {
			return p.Page == 2 && p.PageLimit == 7 && p.Search == "go" && p.Sort == "+title"
		}},
		{"no maximum unless configured", "?page_limit=500", "", 200, func(p store.ListParams) bool { return p.PageLimit == 500 }},
		{"configured maximum", "?page_limit=500", "30", 200, func(p store.ListParams) bool { return p.PageLimit == 30 }},
		{"configured default", "", "30", 200, func(p store.ListParams) bool { return p.PageLimit == 30 }},
		{"filter pairs", "?filter[type]=PASTE", "", 200, func(p store.ListParams) bool {
			and, ok := p.Filters["$and"].(map[string]any)
			return ok && and["type"] == "PASTE"
		}},
		{"bad page", "?page=x", "", 400, nil},
		{"bad limit", "?page_limit=x", "", 400, nil},
		{"bad filters", "?filters=%7Bnot-json", "", 400, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New()
			if tt.pageLimit != "" {
				cfg.Set("pastefy.paginaton.pagelimit", tt.pageLimit)
			}
			a := &app.App{Cfg: cfg, Router: httpx.NewRouter()}
			var got store.ListParams
			a.Router.Get("/list", func(c *httpx.Ctx) (any, error) {
				p, err := a.ListParams(c, "-created_at")
				got = p
				if err != nil {
					return nil, err
				}
				return "ok", nil
			})
			r := serve(a.Router, "GET", "/list"+tt.query, nil)
			if r.code != tt.code {
				t.Fatalf("status %d, want %d (%s)", r.code, tt.code, r.body)
			}
			if tt.code != 200 {
				if r.json(t)["exception"] != "ValidationException" {
					t.Errorf("error %s", r.body)
				}
				return
			}
			if !tt.check(got) {
				t.Errorf("params %+v", got)
			}
		})
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// --- SetupMiddleware ---

type mwServer struct {
	a    *app.App
	keys map[string]string
}

var middlewareNames = []string{
	"auth", "admin", "blocked-check", "awaiting-access-check", "auth-login-required-read", "auth-login-required-create",
	"local-auth-enabled", "local-registration-enabled", "password-reset-enabled", "public-pastes-endpoint",
	"rate-limiter", "image-rate-limiter",
}

// newMWServer builds an app with the middleware, one route per named middleware at /mw/<name> and /whoami, and
// users of each type with a browser session key (named after the user) and an API key ("<name>-api").
func newMWServer(t *testing.T, settings map[string]string) *mwServer {
	t.Helper()
	a := newApp(t, settings)
	a.SetupMiddleware()
	who := func(c *httpx.Ctx) (any, error) {
		out := map[string]any{"user": nil, "key": nil}
		if c.User != nil {
			out["user"] = c.User.ID
		}
		if c.AuthKey != nil {
			out["key"] = c.AuthKey.ID
		}
		return out, nil
	}
	for _, name := range middlewareNames {
		a.Router.Get("/mw/"+name, who, name)
	}
	a.Router.Get("/whoami", who)
	s := &mwServer{a: a, keys: map[string]string{}}
	for _, u := range []struct{ id, typ string }{
		{"user0001", store.UserTypeUser}, {"admin001", store.UserTypeAdmin},
		{"blocked1", store.UserTypeBlocked}, {"await001", store.UserTypeAwaitingAccess},
	} {
		if err := a.Store.SaveUser(&store.User{ID: u.id, Name: store.Ptr(u.id), UniqueName: store.Ptr(u.id),
			AuthProvider: store.Ptr("LOCAL"), Type: store.Ptr(u.typ)}); err != nil {
			t.Fatal(err)
		}
		k := a.Sessions.Start(store.NewAuthKey(u.id, store.AuthKeyUser), false)
		if err := a.Store.SaveAuthKey(k); err != nil {
			t.Fatal(err)
		}
		s.keys[u.id] = *k.Key
		api := store.NewAuthKey(u.id, store.AuthKeyAPI)
		if err := a.Store.SaveAuthKey(api); err != nil {
			t.Fatal(err)
		}
		s.keys[u.id+"-api"] = *api.Key
	}
	return s
}

func (s *mwServer) as(method, path, who string) response {
	h := map[string]string{}
	if who != "" {
		h["Authorization"] = "Bearer " + s.keys[who]
	}
	return serve(s.a.Router, method, path, h)
}

func TestAuthenticate(t *testing.T) {
	captureLog(t)
	s := newMWServer(t, nil)
	key := s.keys["user0001-api"]
	basic := func(raw string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw)) }
	// padded returns user:key with a user name that makes the Base64 need "=" padding
	padded := func(key string) string {
		for user := "u"; ; user += "u" {
			if raw := user + ":" + key; len(raw)%3 != 0 {
				return raw
			}
		}
	}
	tests := []struct {
		name   string
		header map[string]string
		user   any
	}{
		{"signed out", nil, nil},
		{"x-auth-key", map[string]string{"X-Auth-Key": key}, "user0001"},
		{"bearer", map[string]string{"Authorization": "Bearer " + key}, "user0001"},
		{"bearer wins over x-auth-key", map[string]string{"Authorization": "Bearer " + s.keys["admin001-api"], "X-Auth-Key": key}, "admin001"},
		{"basic uses the password part", map[string]string{"Authorization": basic("anything:" + key)}, "user0001"},
		{"basic with empty user name", map[string]string{"Authorization": basic(":" + key)}, "user0001"},
		{"basic without a colon", map[string]string{"Authorization": basic(key)}, nil},
		{"basic with two colons", map[string]string{"Authorization": basic("a:" + key + ":c")}, nil},
		{"basic that isn't base64 keeps x-auth-key", map[string]string{"Authorization": "Basic !!!", "X-Auth-Key": key}, "user0001"},
		{"basic that isn't base64 is signed out", map[string]string{"Authorization": "Basic %%%not-base64"}, nil},
		{"basic with spaces around the base64", map[string]string{"Authorization": basic("u:"+key) + "  "}, "user0001"},
		{"basic without padding", map[string]string{"Authorization": "Basic " + base64.RawStdEncoding.EncodeToString([]byte(padded(key)))}, "user0001"},
		{"basic with a trailing colon", map[string]string{"Authorization": basic("u:" + key + ":")}, "user0001"},
		{"basic with extra spaces before the value", map[string]string{"Authorization": "Basic   " + basic("u:" + key)[6:]}, "user0001"},
		{"other scheme keeps x-auth-key", map[string]string{"Authorization": "Token abc", "X-Auth-Key": key}, "user0001"},
		{"lower-case bearer isn't read", map[string]string{"Authorization": "bearer " + key}, nil},
		{"unknown key", map[string]string{"Authorization": "Bearer nope"}, nil},
		{"empty bearer", map[string]string{"Authorization": "Bearer "}, nil},
		{"browser session key", map[string]string{"Authorization": "Bearer " + s.keys["user0001"]}, "user0001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := serve(s.a.Router, "GET", "/whoami", tt.header)
			if r.code != 200 {
				t.Fatalf("status %d %s", r.code, r.body)
			}
			if got := r.json(t)["user"]; got != tt.user {
				t.Errorf("user %v, want %v", got, tt.user)
			}
			if r.header.Get("Server") != "InteraApps-Pastefy" {
				t.Errorf("Server header %q", r.header.Get("Server"))
			}
		})
	}
}

func TestAuthenticateKeyStates(t *testing.T) {
	captureLog(t)
	s := newMWServer(t, nil)
	a := s.a

	// An ended browser session signs nobody in and is deleted
	expired := a.Sessions.Start(store.NewAuthKey("user0001", store.AuthKeyUser), false)
	expired.ExpiresAt = store.Ptr(time.Now().Add(-time.Minute))
	if err := a.Store.SaveAuthKey(expired); err != nil {
		t.Fatal(err)
	}
	if u := serve(a.Router, "GET", "/whoami", map[string]string{"X-Auth-Key": *expired.Key}).json(t)["user"]; u != nil {
		t.Errorf("expired session signed in %v", u)
	}
	if a.Store.AuthKeyByKey(*expired.Key) != nil {
		t.Error("expired session key wasn't deleted")
	}

	// A key whose user no longer exists signs nobody in
	orphan := store.NewAuthKey("gone0001", store.AuthKeyAPI)
	if err := a.Store.SaveAuthKey(orphan); err != nil {
		t.Fatal(err)
	}
	if u := serve(a.Router, "GET", "/whoami", map[string]string{"X-Auth-Key": *orphan.Key}).json(t)["user"]; u != nil {
		t.Errorf("orphan key signed in %v", u)
	}

	// The request's key is available to handlers
	v := s.as("GET", "/whoami", "user0001-api").json(t)
	if k := a.Store.AuthKeyByKey(s.keys["user0001-api"]); k == nil || v["key"] != float64(k.ID) {
		t.Errorf("auth key %v", v["key"])
	}
}

func TestAuthenticateNeedsASignInMethod(t *testing.T) {
	captureLog(t)
	s := newMWServer(t, map[string]string{"pastefy.localauth": "false"})
	if u := s.as("GET", "/whoami", "user0001-api").json(t)["user"]; u != nil {
		t.Errorf("signed in as %v with no sign-in method configured", u)
	}
	s.a.OAuthProviders = []string{"google"}
	if u := s.as("GET", "/whoami", "user0001-api").json(t)["user"]; u != "user0001" {
		t.Errorf("with an OAuth provider: user %v", u)
	}
}

func TestNamedMiddleware(t *testing.T) {
	captureLog(t)
	type check struct {
		who  string // user id, "" for signed out
		code int
		exc  string
	}
	ok := func(who string) check { return check{who, 200, ""} }
	tests := []struct {
		name     string
		settings map[string]string
		mail     func() bool
		mw       string
		checks   []check
	}{
		{"auth", nil, nil, "auth", []check{
			{"", 401, "AuthenticationException"}, ok("user0001"), ok("admin001"), ok("blocked1"), ok("await001"),
		}},
		{"admin", nil, nil, "admin", []check{
			{"", 401, "AuthenticationException"}, {"user0001", 403, "PermissionsDeniedException"},
			{"blocked1", 403, "PermissionsDeniedException"}, ok("admin001"),
		}},
		{"blocked-check", nil, nil, "blocked-check", []check{
			ok(""), ok("user0001"), ok("await001"), {"blocked1", 401, "BlockedException"},
		}},
		{"awaiting-access-check", nil, nil, "awaiting-access-check", []check{
			ok(""), ok("user0001"), ok("blocked1"), {"await001", 403, "AwaitingAccessException"},
		}},
		{"login required for read, off", nil, nil, "auth-login-required-read", []check{ok(""), ok("blocked1")}},
		{"login required for read, on", map[string]string{"pastefy.loginrequired": "true"}, nil, "auth-login-required-read", []check{
			{"", 401, "AuthenticationException"}, {"blocked1", 401, "AuthenticationException"},
			{"await001", 401, "AuthenticationException"}, ok("user0001"), ok("admin001"),
		}},
		{"the removed PASTEFY_LOGIN_REQUIRED_READ has no effect", map[string]string{"pastefy.loginrequired.read": "true"}, nil, "auth-login-required-read", []check{ok(""), ok("blocked1")}},
		{"login required for read via loginrequired", map[string]string{"pastefy.loginrequired": "true"}, nil, "auth-login-required-read", []check{
			{"", 401, "AuthenticationException"}, ok("user0001"),
		}},
		{"read doesn't need login when only create does", map[string]string{"pastefy.loginrequired.create": "true"}, nil, "auth-login-required-read", []check{ok("")}},
		{"login required for create, off", nil, nil, "auth-login-required-create", []check{ok(""), ok("await001")}},
		{"login required for create, on", map[string]string{"pastefy.loginrequired.create": "true"}, nil, "auth-login-required-create", []check{
			{"", 401, "AuthenticationException"}, {"blocked1", 401, "AuthenticationException"},
			{"await001", 401, "AuthenticationException"}, ok("user0001"),
		}},
		{"create doesn't need login when only read does", map[string]string{"pastefy.loginrequired.read": "true"}, nil, "auth-login-required-create", []check{ok("")}},
		{"local auth on", nil, nil, "local-auth-enabled", []check{ok("")}},
		{"local auth off", map[string]string{"pastefy.localauth": "false"}, nil, "local-auth-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"registration on", nil, nil, "local-registration-enabled", []check{ok("")}},
		{"registration off", map[string]string{"pastefy.localauth.registration": "false"}, nil, "local-registration-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"registration off with local auth off", map[string]string{"pastefy.localauth": "false"}, nil, "local-registration-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"password reset without mail", nil, nil, "password-reset-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"password reset with mail off", nil, func() bool { return false }, "password-reset-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"password reset with mail", nil, func() bool { return true }, "password-reset-enabled", []check{ok("")}},
		{"password reset with mail, local auth off", map[string]string{"pastefy.localauth": "false"}, func() bool { return true }, "password-reset-enabled", []check{{"", 403, "FeatureDisabledException"}}},
		{"public pastes on", nil, nil, "public-pastes-endpoint", []check{ok("")}},
		{"public pastes off", map[string]string{"pastefy.publicpastes": "false"}, nil, "public-pastes-endpoint", []check{{"", 403, "FeatureDisabledException"}, {"admin001", 403, "FeatureDisabledException"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newMWServer(t, tt.settings)
			s.a.MailEnabled = tt.mail
			for _, c := range tt.checks {
				r := s.as("GET", "/mw/"+tt.mw, c.who)
				if r.code != c.code {
					t.Errorf("as %q: status %d, want %d (%s)", c.who, r.code, c.code, r.body)
					continue
				}
				if c.exc != "" {
					if exc := r.json(t)["exception"]; exc != c.exc {
						t.Errorf("as %q: exception %v, want %s", c.who, exc, c.exc)
					}
				}
			}
		})
	}
}

func TestRateLimiterMiddleware(t *testing.T) {
	captureLog(t)
	codes := func(s *mwServer, path string, n int, xff string) []int {
		var out []int
		for i := 0; i < n; i++ {
			out = append(out, serve(s.a.Router, "GET", path, map[string]string{"X-Forwarded-For": xff}).code)
		}
		return out
	}
	eq := func(a, b []int) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	// The test requests come from 192.0.2.1, set as a trusted proxy, so X-Forwarded-For names the client
	t.Cleanup(func() { httpx.SetTrustedProxies("") })

	// Without RATELIMITER_MILLIS the rate limiter does nothing
	s := newMWServer(t, map[string]string{"pastefy.trustedproxies": "192.0.2.1"})
	if got := codes(s, "/mw/rate-limiter", 20, "198.51.100.1"); !eq(got, []int{200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200}) {
		t.Errorf("unlimited: %v", got)
	}
	if r := serve(s.a.Router, "GET", "/mw/rate-limiter", nil); r.header.Get("X-Rate-Limit-Limit") != "" {
		t.Errorf("unlimited rate limiter sets headers: %v", r.header)
	}

	// RATELIMITER_MILLIS with RATELIMITER_LIMIT
	s = newMWServer(t, map[string]string{"ratelimiter.millis": "60000", "ratelimiter.limit": "2", "pastefy.trustedproxies": "192.0.2.1"})
	if got := codes(s, "/mw/rate-limiter", 3, "198.51.100.2"); !eq(got, []int{200, 200, 429}) {
		t.Errorf("limit 2: %v", got)
	}
	if r := serve(s.a.Router, "GET", "/mw/rate-limiter", map[string]string{"X-Forwarded-For": "198.51.100.3"}); r.header.Get("X-Rate-Limit-Limit") != "2" {
		t.Errorf("headers %v", r.header)
	}

	// RATELIMITER_MILLIS alone uses a limit of 5
	s = newMWServer(t, map[string]string{"ratelimiter.millis": "60000", "pastefy.trustedproxies": "192.0.2.1"})
	if got := codes(s, "/mw/rate-limiter", 6, "198.51.100.4"); !eq(got, []int{200, 200, 200, 200, 200, 429}) {
		t.Errorf("default limit: %v", got)
	}

	// The image rate limiter always allows 3 requests in 5 seconds
	s = newMWServer(t, map[string]string{"pastefy.trustedproxies": "192.0.2.1"})
	if got := codes(s, "/mw/image-rate-limiter", 4, "198.51.100.5"); !eq(got, []int{200, 200, 200, 429}) {
		t.Errorf("image rate limiter: %v", got)
	}
	if got := codes(s, "/mw/image-rate-limiter", 1, "198.51.100.6"); !eq(got, []int{200}) {
		t.Errorf("image rate limiter, other client: %v", got)
	}
}

func TestRateLimiterIgnoresUntrustedForwardedFor(t *testing.T) {
	t.Cleanup(func() { httpx.SetTrustedProxies("") })
	s := newMWServer(t, map[string]string{"ratelimiter.millis": "60000", "ratelimiter.limit": "2"})
	// Without PASTEFY_TRUSTED_PROXIES, a new X-Forwarded-For on each request doesn't reset the limit
	got := []int{}
	for i := 0; i < 3; i++ {
		got = append(got, serve(s.a.Router, "GET", "/mw/rate-limiter", map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", 10+i)}).code)
	}
	if !reflect.DeepEqual(got, []int{200, 200, 429}) {
		t.Errorf("changing X-Forwarded-For got around the limit: %v", got)
	}
}

func TestCORS(t *testing.T) {
	captureLog(t)
	s := newMWServer(t, map[string]string{"http.server.cors": "https://app.example"})
	r := s.as("GET", "/whoami", "user0001-api")
	if r.code != 200 || r.header.Get("Access-Control-Allow-Origin") != "https://app.example" || r.json(t)["user"] != "user0001" {
		t.Errorf("GET: %d %v %s", r.code, r.header, r.body)
	}
	if r.header.Get("Access-Control-Allow-Methods") != "" {
		t.Errorf("GET has preflight headers: %v", r.header)
	}
	// A preflight request is answered before routing, for any path
	for _, path := range []string{"/whoami", "/no/such/route"} {
		r = s.as("OPTIONS", path, "")
		if r.code != 200 || r.body != "" {
			t.Errorf("OPTIONS %s: %d %q", path, r.code, r.body)
		}
		for h, want := range map[string]string{"Access-Control-Allow-Origin": "https://app.example", "Access-Control-Allow-Headers": "*", "Access-Control-Allow-Methods": "*"} {
			if r.header.Get(h) != want {
				t.Errorf("OPTIONS %s: %s = %q, want %q", path, h, r.header.Get(h), want)
			}
		}
	}
	// An empty HTTP_SERVER_CORS still counts as set (an empty origin), as in the Java server
	s = newMWServer(t, map[string]string{"http.server.cors": ""})
	if r := s.as("OPTIONS", "/whoami", ""); r.code != 200 || r.header.Get("Access-Control-Allow-Methods") != "*" {
		t.Errorf("empty CORS setting: %d %v", r.code, r.header)
	}

	// Without the setting there are no CORS headers and OPTIONS isn't routed
	s = newMWServer(t, nil)
	r = s.as("GET", "/whoami", "")
	if _, ok := r.header["Access-Control-Allow-Origin"]; ok {
		t.Errorf("CORS header without the setting: %v", r.header)
	}
	if r := s.as("OPTIONS", "/whoami", ""); r.code != 404 {
		t.Errorf("OPTIONS without CORS: %d", r.code)
	}
}

func TestSetupMiddlewareRegistersEveryName(t *testing.T) {
	a := newApp(t, nil)
	a.SetupMiddleware()
	for _, name := range middlewareNames {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("middleware %q isn't registered: %v", name, r)
				}
			}()
			a.Router.Get("/x", func(c *httpx.Ctx) (any, error) { return nil, nil }, name)
		}()
	}
}
