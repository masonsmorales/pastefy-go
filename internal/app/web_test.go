package app_test

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pluginDir makes a plugins folder with one plugin of each kind.
func pluginDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a-front", "plugin.json"), `{"name":"front","description":"has a frontend","frontend":{"folder":"dist","entrypoint":"main.js"}}`)
	writeFile(t, filepath.Join(dir, "a-front", "dist", "main.js"), "console.log('plugin')")
	writeFile(t, filepath.Join(dir, "a-front", "secret.txt"), "outside the frontend folder")
	writeFile(t, filepath.Join(dir, "b-backend", "plugin.json"), `{"name":"backend"}`)
	writeFile(t, filepath.Join(dir, "c-broken", "plugin.json"), `{"name":`)
	writeFile(t, filepath.Join(dir, "d-missing", "README"), "no plugin.json")
	writeFile(t, filepath.Join(dir, "e-unlisted", "plugin.json"), `{"name":"unlisted","listed":false,"frontend":{"folder":"dist"}}`)
	writeFile(t, filepath.Join(dir, "plain-file.json"), `{"name":"not a folder"}`)
	return dir
}

func TestLoadPlugins(t *testing.T) {
	buf := captureLog(t)
	plugins := app.LoadPlugins(pluginDir(t))
	var names []string
	for _, p := range plugins {
		names = append(names, p.Config.Name)
	}
	if strings.Join(names, ",") != "front,backend,unlisted" {
		t.Fatalf("plugins %v", names)
	}
	front, backend, unlisted := plugins[0], plugins[1], plugins[2]
	if front.Config.Frontend == nil || front.Config.Frontend.Folder != "dist" || front.Config.Frontend.Entrypoint != "main.js" || front.Config.Description != "has a frontend" {
		t.Errorf("front config %+v", front.Config)
	}
	if filepath.Base(front.Path) != "a-front" {
		t.Errorf("front path %s", front.Path)
	}
	if front.Config.Listed == nil || !*front.Config.Listed || backend.Config.Listed == nil || !*backend.Config.Listed {
		t.Error("listed should default to true")
	}
	if unlisted.Config.Listed == nil || *unlisted.Config.Listed {
		t.Error("listed false was lost")
	}
	if front.PublicFolder() != "/assets/plugins/front" {
		t.Errorf("PublicFolder %s", front.PublicFolder())
	}
	log := buf.String()
	for _, want := range []string{"Registered plugin front", "Registered plugin backend", "plugin c-broken: plugin.json can't be read", "plugin d-missing: "} {
		if !strings.Contains(log, want) {
			t.Errorf("log has no %q:\n%s", want, log)
		}
	}
	if app.LoadPlugins(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Error("a missing plugins folder should give no plugins")
	}
}

const testIndex = `<html><head><script>window.registerPastefyPlugin = [
/*PASTEFY_PLUGINS*/
]</script><!--CUSTOM_HEADERS--></head><body><!--CUSTOM_BODY--><div id="app"></div><!--CUSTOM_BODY--></body></html>`

func testSite() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(testIndex)},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"assets/style.css":     {Data: []byte("body{}")},
		"assets/sub/deep.js":   {Data: []byte("deep")},
		"robots.txt":           {Data: []byte("User-agent: *\n")},
		"image.zzqq":           {Data: []byte("\x89PNG\r\n\x1a\n0000")},
		"folder/inner.txt":     {Data: []byte("inner")},
		"manifest.json":        {Data: []byte(`{"name":"Pastefy"}`)},
		"plugin.json":          {Data: []byte("site root plugin.json")},
		"assets/plugins/x.txt": {Data: []byte("site file under the plugin prefix")},
	}
}

func TestSetupWeb(t *testing.T) {
	captureLog(t)
	a := newApp(t, map[string]string{
		"pastefy.customheader": `<meta name="custom" content="h">`,
		"pastefy.custombody":   `<script>b()</script>`,
	})
	a.SetupMiddleware()
	// API routes come before the web app's
	a.Router.Get("/api/v2/app/info", func(c *httpx.Ctx) (any, error) { return map[string]bool{"api": true}, nil })
	a.SetupWeb(testSite(), app.LoadPlugins(pluginDir(t)))

	home := serve(a.Router, "GET", "/", nil)
	if home.code != 200 || home.header.Get("Content-Type") != "text/html; charset=UTF-8" {
		t.Fatalf("home: %d %v", home.code, home.header)
	}
	if home.body != a.HomeHTML {
		t.Error("home page isn't HomeHTML")
	}
	for _, want := range []string{
		`<meta name="custom" content="h"></head>`,
		`<body><script>b()</script><div id="app"></div><script>b()</script></body>`,
		`"entrypoint": "/assets/plugins/front/main.js"},`,
		`{"config": {"name":"front","description":"has a frontend","frontend":{"folder":"dist","entrypoint":"main.js"},"listed":true}, "entrypoint"`,
	} {
		if !strings.Contains(home.body, want) {
			t.Errorf("home page has no %q:\n%s", want, home.body)
		}
	}
	for _, gone := range []string{"/*PASTEFY_PLUGINS*/", "<!--CUSTOM_HEADERS-->", "<!--CUSTOM_BODY-->", `"backend"`, `"unlisted"`} {
		if strings.Contains(home.body, gone) {
			t.Errorf("home page still has %q", gone)
		}
	}

	tests := []struct {
		name, path string
		code       int
		ctPrefix   string
		body       string // "" means the home page
		cache      string
	}{
		{"asset", "/assets/index-abc.js", 200, "text/javascript", "console.log(1)", "public, max-age=604800, immutable"},
		{"stylesheet", "/assets/style.css", 200, "text/css", "body{}", "public, max-age=604800, immutable"},
		{"nested asset", "/assets/sub/deep.js", 200, "text/javascript", "deep", "public, max-age=604800, immutable"},
		{"missing asset is a JSON 404", "/assets/missing.js", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"asset folder is a 404", "/assets/sub", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"assets root is a 404", "/assets", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"asset path can't leave the site", "/assets/../../../etc/passwd", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"registered API route", "/api/v2/app/info", 200, "application/json", `{"api":true}`, ""},
		{"unknown API route is a JSON 404", "/api/v2/nothing", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"API root is a JSON 404", "/api", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"static file", "/robots.txt", 200, "text/plain", "User-agent: *\n", ""},
		{"static JSON", "/manifest.json", 200, "application/json", `{"name":"Pastefy"}`, ""},
		{"unknown extension is sniffed", "/image.zzqq", 200, "image/png", "\x89PNG\r\n\x1a\n0000", ""},
		{"index.html is the built home page", "/index.html", 200, "text/html; charset=UTF-8", "", ""},
		{"SPA route", "/abc123", 200, "text/html; charset=UTF-8", "", ""},
		{"nested SPA route", "/user/settings/profile", 200, "text/html; charset=UTF-8", "", ""},
		{"folder falls back to the home page", "/folder", 200, "text/html; charset=UTF-8", "", ""},
		{"file in a folder", "/folder/inner.txt", 200, "text/plain", "inner", ""},
		{"plugin file", "/assets/plugins/front/main.js", 200, "text/javascript", "console.log('plugin')", ""},
		{"plugin path can't leave its frontend folder", "/assets/plugins/front/../secret.txt", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
		{"missing plugin file falls back to the site's assets", "/assets/plugins/x.txt", 200, "text/plain", "site file under the plugin prefix", "public, max-age=604800, immutable"},
		{"plugin without a frontend has no route", "/assets/plugins/backend/plugin.json", 404, "application/json", `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := serve(a.Router, "GET", tt.path, nil)
			want := tt.body
			if want == "" {
				want = a.HomeHTML
			}
			if r.code != tt.code || r.body != want {
				t.Errorf("GET %s: %d %q, want %d %q", tt.path, r.code, r.body, tt.code, want)
			}
			if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, tt.ctPrefix) {
				t.Errorf("GET %s: content type %q, want %q...", tt.path, ct, tt.ctPrefix)
			}
			if cc := r.header.Get("Cache-Control"); cc != tt.cache {
				t.Errorf("GET %s: Cache-Control %q, want %q", tt.path, cc, tt.cache)
			}
		})
	}

	if r := serve(a.Router, "HEAD", "/assets/index-abc.js", nil); r.code != 200 {
		t.Errorf("HEAD asset: %d", r.code)
	}
	if r := serve(a.Router, "POST", "/assets/index-abc.js", nil); r.code != 404 || r.body != "Page not found!" {
		t.Errorf("POST asset: %d %q", r.code, r.body)
	}
	// The interceptors still run for web routes
	if r := serve(a.Router, "GET", "/robots.txt", nil); r.header.Get("Server") != "InteraApps-Pastefy" {
		t.Errorf("Server header %q", r.header.Get("Server"))
	}
}

func TestSetupWebWithoutPluginsOrCustomHTML(t *testing.T) {
	captureLog(t)
	a := newApp(t, nil)
	a.SetupWeb(testSite(), nil)
	want := strings.NewReplacer("/*PASTEFY_PLUGINS*/", "", "<!--CUSTOM_HEADERS-->", "", "<!--CUSTOM_BODY-->", "").Replace(testIndex)
	if a.HomeHTML != want {
		t.Errorf("HomeHTML %q, want %q", a.HomeHTML, want)
	}
	// Only plugins with both a folder and an entry point get a route and a registration
	b := newApp(t, nil)
	b.SetupWeb(testSite(), []app.Plugin{
		{Path: t.TempDir(), Config: app.PluginConfig{Name: "noentry", Frontend: &app.PluginFrontend{Folder: "dist"}}},
		{Path: t.TempDir(), Config: app.PluginConfig{Name: "nofolder", Frontend: &app.PluginFrontend{Entrypoint: "x.js"}}},
	})
	if b.HomeHTML != want {
		t.Errorf("incomplete plugins were registered: %q", b.HomeHTML)
	}
}

func TestSetupWebWithoutIndex(t *testing.T) {
	buf := captureLog(t)
	a := newApp(t, nil)
	a.SetupWeb(fstest.MapFS{"assets/app.js": {Data: []byte("js")}}, nil)
	if a.HomeHTML != "" {
		t.Errorf("HomeHTML %q", a.HomeHTML)
	}
	notFound := `{"success":false,"exception":"NotFoundException","message":"Resource not found","error":true,"exists":false}`
	for _, path := range []string{"/", "/index.html", "/some/spa/route"} {
		if r := serve(a.Router, "GET", path, nil); r.code != 404 || r.body != notFound {
			t.Errorf("GET %s: %d %q", path, r.code, r.body)
		}
	}
	if r := serve(a.Router, "GET", "/assets/app.js", nil); r.code != 200 || r.body != "js" {
		t.Errorf("asset without index.html: %d %q", r.code, r.body)
	}
	if strings.Contains(buf.String(), "isn't built into this binary") {
		t.Error("the missing web app was reported before the server starts")
	}
	a.RunBeforeServe()
	if !strings.Contains(buf.String(), "The web app isn't built into this binary (web/dist/index.html is missing); only the API is served") {
		t.Errorf("log %q", buf.String())
	}
}

func TestPluginConfigJSON(t *testing.T) {
	listed := false
	b, _ := json.Marshal(app.PluginConfig{Name: "n", Listed: &listed})
	if string(b) != `{"name":"n","listed":false}` {
		t.Errorf("got %s", b)
	}
}

// brokenFS opens "stat-fails.txt" as a file whose Stat fails, and lets "read-fails.txt" be opened only once, so
// the read after the check fails.
type brokenFS struct {
	fstest.MapFS
	opened map[string]int
}

type badStatFile struct{ fs.File }

func (badStatFile) Stat() (fs.FileInfo, error) { return nil, errors.New("stat failed") }

func (b *brokenFS) Open(name string) (fs.File, error) {
	b.opened[name]++
	switch {
	case name == "stat-fails.txt":
		f, err := b.MapFS.Open(name)
		if err != nil {
			return nil, err
		}
		return badStatFile{f}, nil
	case name == "read-fails.txt" && b.opened[name] > 1:
		return nil, errors.New("gone")
	}
	return b.MapFS.Open(name)
}

// ReadFile hides MapFS.ReadFile so fs.ReadFile goes through Open.
func (b *brokenFS) ReadFile(name string) ([]byte, error) {
	f, err := b.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func TestSetupWebUnreadableFiles(t *testing.T) {
	captureLog(t)
	site := &brokenFS{MapFS: testSite(), opened: map[string]int{}}
	site.MapFS["stat-fails.txt"] = &fstest.MapFile{Data: []byte("s")}
	site.MapFS["read-fails.txt"] = &fstest.MapFile{Data: []byte("r")}
	a := newApp(t, nil)
	a.SetupWeb(site, nil)
	// A file that can't be read is treated as missing: the SPA fallback answers
	for _, path := range []string{"/stat-fails.txt", "/read-fails.txt"} {
		if r := serve(a.Router, "GET", path, nil); r.code != 200 || r.body != a.HomeHTML {
			t.Errorf("GET %s: %d %q", path, r.code, r.body)
		}
	}
	if site.opened["read-fails.txt"] < 2 {
		t.Error("read-fails.txt wasn't read after it was checked")
	}
}
