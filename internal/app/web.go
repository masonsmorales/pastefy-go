package app

import (
	"encoding/json"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// Plugin is a frontend plugin from plugins/<folder>/plugin.json. Its files are served under
// /assets/plugins/<name> and its entry point is registered in index.html.
type Plugin struct {
	Path   string
	Config PluginConfig
}

// PluginConfig is plugin.json.
type PluginConfig struct {
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Icon        string          `json:"icon,omitempty"`
	Frontend    *PluginFrontend `json:"frontend,omitempty"`
	Listed      *bool           `json:"listed,omitempty"`
}

// PluginFrontend is the frontend part of plugin.json.
type PluginFrontend struct {
	Folder     string `json:"folder,omitempty"`
	Entrypoint string `json:"entrypoint,omitempty"`
}

// PublicFolder is where the plugin's files are served.
func (p Plugin) PublicFolder() string { return "/assets/plugins/" + p.Config.Name }

// LoadPlugins reads every plugins/<folder>/plugin.json.
func LoadPlugins(dir string) []Plugin {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Plugin
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(filepath.Join(p, "plugin.json"))
		if err != nil {
			log.Printf("plugin %s: %v", e.Name(), err)
			continue
		}
		var cfg PluginConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			log.Printf("plugin %s: plugin.json can't be read: %v", e.Name(), err)
			continue
		}
		if cfg.Listed == nil {
			t := true
			cfg.Listed = &t
		}
		log.Printf("Registered plugin %s", cfg.Name)
		out = append(out, Plugin{Path: p, Config: cfg})
	}
	return out
}

// SetupWeb builds index.html (custom header and body, plugin list) and adds the routes for the web app. Call it
// after every API route is registered: the web app's routes come last, as in the Java server.
func (a *App) SetupWeb(site fs.FS, plugins []Plugin) {
	var withFrontend []Plugin
	for _, p := range plugins {
		if p.Config.Frontend != nil && p.Config.Frontend.Folder != "" && p.Config.Frontend.Entrypoint != "" {
			withFrontend = append(withFrontend, p)
		}
	}

	if data, err := fs.ReadFile(site, "index.html"); err == nil {
		var reg strings.Builder
		for _, p := range withFrontend {
			cfgJSON, _ := json.Marshal(p.Config)
			reg.WriteString(`{"config": ` + string(cfgJSON) + `, "entrypoint": "` + p.PublicFolder() + "/" + p.Config.Frontend.Entrypoint + `"},` + "\n")
		}
		html := strings.Replace(string(data), "/*PASTEFY_PLUGINS*/", reg.String(), 1)
		html = strings.ReplaceAll(html, "<!--CUSTOM_HEADERS-->", a.Cfg.Get("pastefy.customheader", ""))
		html = strings.ReplaceAll(html, "<!--CUSTOM_BODY-->", a.Cfg.Get("pastefy.custombody", ""))
		a.HomeHTML = html
	} else {
		a.BeforeServe(func() {
			log.Printf("The web app isn't built into this binary (web/dist/index.html is missing); only the API is served")
		})
	}

	r := a.Router
	for _, p := range withFrontend {
		pl := p
		root := filepath.Join(pl.Path, pl.Config.Frontend.Folder)
		log.Printf("Registered plugin %s frontend directory\n- Public: %s\n- Path: %s", pl.Config.Name, pl.PublicFolder(), root)
		r.Get(pl.PublicFolder()+"/{*:path}", func(c *httpx.Ctx) (any, error) {
			return serveFile(c, os.DirFS(root), c.Param("path"))
		})
	}

	home := func(c *httpx.Ctx) (any, error) {
		if a.HomeHTML == "" {
			return nil, httpx.NotFound()
		}
		c.SetHeader("Content-Type", "text/html; charset=UTF-8")
		return a.HomeHTML, nil
	}
	r.Get("/", home)
	r.Get("/assets/{*:path}", func(c *httpx.Ctx) (any, error) {
		c.SetHeader("Cache-Control", "public, max-age=604800, immutable")
		res, err := serveFile(c, site, "assets/"+c.Param("path"))
		if err == httpx.ErrNext {
			c.W.Header().Del("Cache-Control")
			return nil, httpx.NotFound()
		}
		return res, err
	})
	r.Get("/api/{*:path}", func(c *httpx.Ctx) (any, error) { return nil, httpx.NotFound() })
	r.Get("/{*:path}", func(c *httpx.Ctx) (any, error) {
		p := c.Param("path")
		if p != "" && p != "index.html" {
			if res, err := serveFile(c, site, p); err != httpx.ErrNext {
				return res, err
			}
		}
		return home(c)
	})
}

// serveFile writes a file from fsys, or returns ErrNext when there is none.
func serveFile(c *httpx.Ctx, fsys fs.FS, name string) (any, error) {
	name = path.Clean("/" + name)[1:]
	if name == "" || strings.HasPrefix(name, "..") {
		return nil, httpx.ErrNext
	}
	f, err := fsys.Open(name)
	if err != nil {
		return nil, httpx.ErrNext
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return nil, httpx.ErrNext
	}
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, httpx.ErrNext
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	return httpx.Raw{ContentType: ct, Body: data}, nil
}
