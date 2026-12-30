package features

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
)

// TestRegisterWiresEveryFeature checks that Register adds one or more routes of each feature package, the
// integrations' commands and the OAuth providers. An unmatched route answers the router's plain "Page not found!";
// every route below must reach a handler instead.
func TestRegisterWiresEveryFeature(t *testing.T) {
	a := testapp.New(t, map[string]string{
		"pastefy.upload.dir":    filepath.Join(t.TempDir(), "uploads"),
		"oauth2.discord.id":     "dc-client",
		"oauth2.discord.secret": "dc-secret",
	})
	a.SetupMiddleware()
	Register(a)

	if got := strings.Join(a.OAuthProviders, ","); got != "discord" {
		t.Errorf("OAuth providers %q, want discord", got)
	}
	for _, name := range []string{"admin", "automigrateelastic", "syncelastic", "syncminio", "movesmallfilestodb"} {
		if _, ok := app.LookupCommand(name); !ok {
			t.Errorf("command %q not registered", name)
		}
	}

	srv := httptest.NewServer(a.Router)
	t.Cleanup(srv.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	cases := []struct {
		feature, method, path string
		want                  int
	}{
		// api
		{"api", "GET", "/api/v2/app/info", 200},
		{"api", "GET", "/api/v2/user", 200},
		{"api", "GET", "/api/v2/user/pastes", 401},
		{"api", "GET", "/api/v2/admin/users", 401},
		{"api", "GET", "/api/v2/public/tags", 200},
		{"api", "POST", "/api/v2/folder", 401},
		// pastes
		{"pastes", "GET", "/api/v2/paste", 200},
		{"pastes", "GET", "/api/v2/paste/nope0000", 404},
		{"pastes", "GET", "/nope0000/raw", 404},
		{"pastes", "GET", "/api/v2/public-pastes/latest", 200},
		{"pastes", "POST", "/api/v2/paste/nope0000/star", 401},
		// auth (local sign-in)
		{"auth", "POST", "/api/v2/auth/local/login", 400},
		{"auth", "POST", "/api/v2/auth/logout", 401},
		// oauth
		{"oauth", "GET", "/api/v2/auth/oauth2/discord", 302},
		{"oauth", "POST", "/api/v2/auth/iaea", 404},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if string(body) == "Page not found!" {
			t.Errorf("%s: %s %s has no route", c.feature, c.method, c.path)
			continue
		}
		if res.StatusCode != c.want {
			t.Errorf("%s: %s %s answered %d, want %d (%s)", c.feature, c.method, c.path, res.StatusCode, c.want, body)
		}
	}

	// A path no feature handles still falls through to the router's own 404
	res, err := client.Get(srv.URL + "/api/v2/does/not/exist")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 404 || string(body) != "Page not found!" {
		t.Errorf("unknown path: %d %q", res.StatusCode, body)
	}
}
