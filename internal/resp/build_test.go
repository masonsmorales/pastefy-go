package resp

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Tests for the response builders against a real (SQLite) store. Expected bodies are written out in full so that
// a renamed key, a field that stops being omitted or a timestamp in the wrong format shows up as a diff.

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newApp(t *testing.T) (*app.App, *store.User) {
	t.Helper()
	a := testapp.New(t, nil)
	return a, testapp.User(t, a, "user0001", "mason")
}

// storedPaste reads the paste back from the database, so the timestamps went through a round trip.
func storedPaste(t *testing.T, a *app.App, key string) *store.Paste {
	t.Helper()
	p := a.Store.PasteByKey(key)
	if p == nil {
		t.Fatalf("paste %s not stored", key)
	}
	return p
}

func TestNewPasteNil(t *testing.T) {
	a, u := newApp(t)
	if got := mustJSON(t, NewPaste(a, nil, u, true, true)); got != `{"exists":false,"encrypted":false}` {
		t.Errorf("missing paste: %s", got)
	}
}

func TestNewPasteJSON(t *testing.T) {
	a, owner := newApp(t)
	other := testapp.User(t, a, "user0002", "other")

	testapp.Paste(t, a, "plain001", "Hello", "hello world", nil)
	testapp.Paste(t, a, "owned001", "Mine", "mine", owner)
	tagged := testapp.Paste(t, a, "tagged01", "Tagged", "t", owner)
	a.Store.AddTag(tagged, "go")
	a.Store.AddTag(tagged, "pastefy")

	enc := testapp.Paste(t, a, "secret01", "Enc", "U2FsdGVkX1+abc", owner)
	enc.Encrypted = store.Ptr(true)
	enc.Visibility = store.Ptr(store.VisibilityPrivate)
	enc.Folder = store.Ptr("fold0001")
	enc.ForkedFrom = store.Ptr("plain001")
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	enc.ExpireAt = &exp
	if err := a.Store.UpdatePasteRow(enc); err != nil {
		t.Fatal(err)
	}

	unset := testapp.Paste(t, a, "unset001", "No visibility", "x", nil)
	unset.Visibility = nil
	unset.Type = nil
	unset.Encrypted = nil
	if err := a.Store.UpdatePasteRow(unset); err != nil {
		t.Fatal(err)
	}

	if err := a.DB.Insert("paste_stars", &store.PasteStar{Paste: store.Ptr("owned001"), UserID: store.Ptr(other.ID)}); err != nil {
		t.Fatal(err)
	}

	const ts = `"created_at":"2026-12-30T00:21:09Z"`
	cases := []struct {
		name                 string
		key                  string
		current              *store.User
		fetchStar, fetchUser bool
		want                 string
	}{
		{"anonymous public paste", "plain001", nil, true, true,
			`{"exists":true,"id":"plain001","content":"hello world","title":"Hello","encrypted":false,"visibility":"PUBLIC","raw_url":"http://localhost:1234/plain001/raw","type":"PASTE",` + ts + `,"tags":[]}`},
		{"owner left out unless fetched", "owned001", nil, false, false,
			`{"exists":true,"id":"owned001","content":"mine","title":"Mine","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/owned001/raw","type":"PASTE",` + ts + `,"tags":[]}`},
		{"owner fetched", "owned001", nil, false, true,
			`{"exists":true,"id":"owned001","content":"mine","title":"Mine","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/owned001/raw","type":"PASTE",` + ts + `,"user":{"id":"user0001","name":"mason","display_name":"mason"},"tags":[]}`},
		{"starred by the current user", "owned001", other, true, false,
			`{"exists":true,"id":"owned001","content":"mine","title":"Mine","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/owned001/raw","type":"PASTE",` + ts + `,"starred":true,"tags":[]}`},
		{"not starred is written as false", "owned001", owner, true, false,
			`{"exists":true,"id":"owned001","content":"mine","title":"Mine","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/owned001/raw","type":"PASTE",` + ts + `,"starred":false,"tags":[]}`},
		{"star not fetched", "owned001", other, false, false,
			`{"exists":true,"id":"owned001","content":"mine","title":"Mine","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/owned001/raw","type":"PASTE",` + ts + `,"tags":[]}`},
		{"tags in the order added", "tagged01", nil, false, false,
			`{"exists":true,"id":"tagged01","content":"t","title":"Tagged","encrypted":false,"user_id":"user0001","visibility":"PUBLIC","raw_url":"http://localhost:1234/tagged01/raw","type":"PASTE",` + ts + `,"tags":["go","pastefy"]}`},
		{"encrypted private paste in a folder", "secret01", owner, false, false,
			`{"exists":true,"id":"secret01","content":"U2FsdGVkX1+abc","title":"Enc","encrypted":true,"folder":"fold0001","user_id":"user0001","visibility":"PRIVATE","forked_from":"plain001","raw_url":"http://localhost:1234/secret01/raw","type":"PASTE",` + ts + `,"expire_at":"2027-01-02T03:04:05Z","tags":[]}`},
		{"unset visibility reads as UNLISTED, unset type is left out", "unset001", nil, false, false,
			`{"exists":true,"id":"unset001","content":"x","title":"No visibility","encrypted":false,"visibility":"UNLISTED","raw_url":"http://localhost:1234/unset001/raw",` + ts + `,"tags":[]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := mustJSON(t, NewPaste(a, storedPaste(t, a, c.key), c.current, c.fetchStar, c.fetchUser))
			if got != c.want {
				t.Errorf("\n got %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestNewPasteContentAndTimes(t *testing.T) {
	a, _ := newApp(t)
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skipf("no tz database: %v", err)
	}
	created := time.Date(2026, 12, 29, 16, 21, 9, 123_000_000, la) // 2026-12-30T00:21:09.123Z
	micro := time.Date(2026, 12, 30, 0, 0, 0, 1_000, time.UTC)

	cases := []struct {
		name string
		p    *store.Paste
		want string
	}{
		{"nil content is left out, times in UTC with milliseconds",
			&store.Paste{Key: "k1", CreatedAt: &created},
			`{"exists":true,"id":"k1","encrypted":false,"visibility":"UNLISTED","raw_url":"http://localhost:1234/k1/raw","created_at":"2026-12-30T00:21:09.123Z","tags":[]}`},
		{"empty content is written",
			&store.Paste{Key: "k2", Content: store.Ptr(""), ExpireAt: &micro},
			`{"exists":true,"id":"k2","content":"","encrypted":false,"visibility":"UNLISTED","raw_url":"http://localhost:1234/k2/raw","expire_at":"2026-12-30T00:00:00.000001Z","tags":[]}`},
		{"special characters escaped",
			&store.Paste{Key: "k3", Content: store.Ptr("<a href=\"x\">&</a>\n"), Title: store.Ptr("ñandutí")},
			`{"exists":true,"id":"k3","content":"\u003ca href=\"x\"\u003e\u0026\u003c/a\u003e\n","title":"ñandutí","encrypted":false,"visibility":"UNLISTED","raw_url":"http://localhost:1234/k3/raw","tags":[]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustJSON(t, NewPaste(a, c.p, nil, true, true)); got != c.want {
				t.Errorf("\n got %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestNewPasteFile(t *testing.T) {
	a, owner := newApp(t)
	p := testapp.Paste(t, a, "file0001", "pic.png", "", owner)
	p.Type = store.Ptr(store.PasteTypeFile)
	if err := a.Store.UpdatePasteRow(p); err != nil {
		t.Fatal(err)
	}
	q := testapp.Paste(t, a, "file0002", "doc.bin", "", owner)
	q.Type = store.Ptr(store.PasteTypeFile)
	if err := a.Store.UpdatePasteRow(q); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 0, 21, 9, 0, time.UTC)
	files := []*store.PasteFile{
		{Paste: store.Ptr("file0001"), FileName: store.Ptr("pic.png"), ContentType: store.Ptr("text/html"), DetectedType: store.Ptr("image/png"),
			Size: store.Ptr(int64(42)), SHA256: store.Ptr("abc123"), StoragePath: store.Ptr("fi/file0001"), CreatedAt: now, UpdatedAt: now},
		{Paste: store.Ptr("file0002"), FileName: store.Ptr("doc.bin"), ContentType: store.Ptr("application/octet-stream"),
			Size: store.Ptr(int64(7)), StoragePath: store.Ptr("fi/file0002"), CreatedAt: now, UpdatedAt: now},
	}
	for _, f := range files {
		if err := a.DB.Insert("paste_files", f); err != nil {
			t.Fatal(err)
		}
	}
	// A FILE paste with no file row has no "file" key
	missing := testapp.Paste(t, a, "file0003", "gone", "", owner)
	missing.Type = store.Ptr(store.PasteTypeFile)
	if err := a.Store.UpdatePasteRow(missing); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		// The detected type wins over the browser's claim, and only detected images are previewable
		"file0001": `"file":{"name":"pic.png","size":42,"content_type":"image/png","previewable":true,"sha256":"abc123","download_url":"http://localhost:1234/api/v2/paste/file0001/file"}`,
		"file0002": `"file":{"name":"doc.bin","size":7,"content_type":"application/octet-stream","previewable":false,"download_url":"http://localhost:1234/api/v2/paste/file0002/file"}`,
		"file0003": ``,
	}
	for key, want := range cases {
		got := mustJSON(t, NewPaste(a, storedPaste(t, a, key), nil, false, false))
		if want == "" {
			if strings.Contains(got, `"file"`) {
				t.Errorf("%s: unexpected file info: %s", key, got)
			}
			continue
		}
		if !strings.Contains(got, `"type":"FILE"`) || !strings.Contains(got, want+`,"tags":[]}`) {
			t.Errorf("%s:\n got %s\nwant ...%s", key, got, want)
		}
		if !strings.Contains(got, `"content":""`) {
			t.Errorf("%s: file pastes keep their empty content: %s", key, got)
		}
	}
}

func TestShortenContent(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"short", "abc", "abc"},
		{"exactly 303 kept", strings.Repeat("a", 303), strings.Repeat("a", 303)},
		{"304 cut to 300 and dots", strings.Repeat("a", 304), strings.Repeat("a", 300) + "..."},
		{"counts runes, not bytes", strings.Repeat("ñ", 303), strings.Repeat("ñ", 303)},
		{"multi-byte cut on a rune boundary", strings.Repeat("日", 400), strings.Repeat("日", 300) + "..."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &Paste{Content: store.Ptr(c.in)}
			if r := p.ShortenContent(); r != p {
				t.Error("ShortenContent should return its receiver")
			}
			if *p.Content != c.want {
				t.Errorf("got %d runes %q..., want %d runes", len([]rune(*p.Content)), (*p.Content)[:min(10, len(*p.Content))], len([]rune(c.want)))
			}
		})
	}
	var nilContent Paste
	if nilContent.ShortenContent().Content != nil {
		t.Error("nil content should stay nil")
	}
}

func TestPasteFor(t *testing.T) {
	a, owner := newApp(t)
	long := strings.Repeat("x", 400)
	p := testapp.Paste(t, a, "long0001", "Long", long, owner)
	gen := time.Date(2026, 12, 30, 0, 21, 9, 0, time.UTC)
	info := &store.PasteAIInfo{PasteID: p.ID, Description: store.Ptr("A long paste"), TagsJSON: store.Ptr(`["x","y"]`),
		WarningsJSON: store.Ptr(`[{"severity":2}]`), Dangerous: store.Ptr(true), SuggestedFilename: store.Ptr("long.txt"),
		GeneratedAt: &gen, CreatedAt: gen, UpdatedAt: gen}
	if err := a.DB.Insert("paste_ai_info", info); err != nil {
		t.Fatal(err)
	}
	plain := testapp.Paste(t, a, "noai0001", "No AI", "short", nil)

	ctx := func(query string, u *store.User) *httpx.Ctx {
		return &httpx.Ctx{W: httptest.NewRecorder(), R: httptest.NewRequest("GET", "/x?"+query, nil), User: u}
	}
	cases := []struct {
		name      string
		p         *store.Paste
		query     string
		user      *store.User
		fetchStar bool
		check     func(t *testing.T, r *Paste, body string)
	}{
		{"full content by default", p, "", nil, false, func(t *testing.T, r *Paste, body string) {
			if *r.Content != long || r.AIInfo != nil || strings.Contains(body, "ai_info") {
				t.Errorf("got %s", body)
			}
		}},
		{"shorten_content=true", p, "shorten_content=true", nil, false, func(t *testing.T, r *Paste, _ string) {
			if *r.Content != strings.Repeat("x", 300)+"..." {
				t.Errorf("content not shortened: %d", len(*r.Content))
			}
		}},
		{"shorten_content is case-insensitive", p, "shorten_content=TRUE", nil, false, func(t *testing.T, r *Paste, _ string) {
			if len(*r.Content) != 303 {
				t.Errorf("content length %d", len(*r.Content))
			}
		}},
		{"shorten_content=1 is not true", p, "shorten_content=1", nil, false, func(t *testing.T, r *Paste, _ string) {
			if *r.Content != long {
				t.Error("content shortened")
			}
		}},
		{"with_ai_analysis adds the summary", p, "with_ai_analysis=true", nil, false, func(t *testing.T, r *Paste, body string) {
			want := `"ai_info":{"dangerous":true,"suggested_filename":"long.txt","warnings":[{"severity":2}],"tags":["x","y"],"description":"A long paste"}`
			if !strings.Contains(body, want) {
				t.Errorf("\n got %s\nwant ...%s", body, want)
			}
		}},
		{"with_ai_analysis without a summary", plain, "with_ai_analysis=true", nil, false, func(t *testing.T, r *Paste, body string) {
			if r.AIInfo != nil || strings.Contains(body, "ai_info") {
				t.Errorf("got %s", body)
			}
		}},
		{"the request's user gets starred", plain, "", owner, true, func(t *testing.T, r *Paste, body string) {
			if r.Starred == nil || *r.Starred || !strings.Contains(body, `"starred":false`) {
				t.Errorf("got %s", body)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := PasteFor(a, ctx(c.query, c.user), storedPaste(t, a, c.p.Key), c.fetchStar, false)
			c.check(t, r, mustJSON(t, r))
		})
	}
}

func TestNewAIInfo(t *testing.T) {
	cases := []struct {
		name string
		in   *store.PasteAIInfo
		want string
	}{
		{"nil", nil, `null`},
		{"empty: dangerous always written", &store.PasteAIInfo{}, `{"dangerous":false}`},
		{"all fields", &store.PasteAIInfo{Dangerous: store.Ptr(true), SuggestedFilename: store.Ptr("a.go"),
			WarningsJSON: store.Ptr(`[]`), TagsJSON: store.Ptr(`["go"]`), Description: store.Ptr("Go code")},
			`{"dangerous":true,"suggested_filename":"a.go","warnings":[],"tags":["go"],"description":"Go code"}`},
		{"invalid JSON columns left out", &store.PasteAIInfo{WarningsJSON: store.Ptr(`[oops`), TagsJSON: store.Ptr(`{`)},
			`{"dangerous":false}`},
		{"internal columns never written", &store.PasteAIInfo{PasteID: 9, Provider: store.Ptr("openai"), Model: store.Ptr("m"), MaxSeverity: store.Ptr(3)},
			`{"dangerous":false}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustJSON(t, NewAIInfo(c.in)); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestNewPublicUser(t *testing.T) {
	cases := []struct {
		name string
		in   *store.User
		want string
	}{
		{"nil", nil, `null`},
		{"id only", &store.User{ID: "u1"}, `{"id":"u1"}`},
		{"name is the username, display_name the name; private fields never written",
			&store.User{ID: "u1", UniqueName: store.Ptr("mason"), Name: store.Ptr("Mason M"), Avatar: store.Ptr("https://a.test/1"),
				Email: store.Ptr("m@example.com"), PasswordHash: store.Ptr("$argon2id$x"), AuthID: store.Ptr("sub"), Type: store.Ptr("ADMIN"),
				TimeZone: store.Ptr("UTC")},
			`{"id":"u1","name":"mason","avatar":"https://a.test/1","display_name":"Mason M"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustJSON(t, NewPublicUser(c.in)); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestNewUser(t *testing.T) {
	a := testapp.New(t, nil)
	a.OAuthProviders = []string{"google", "discord"}
	a.LocalAuthEnabled = true
	a.LocalRegistrationEnabled = false
	a.MailEnabled = func() bool { return true }

	const opts = `"auth_types":["google","discord"],"local_auth_enabled":true,"registration_enabled":false,"password_reset_enabled":true`
	cases := []struct {
		name string
		u    *store.User
		want string
	}{
		{"signed out", nil, `{"logged_in":false,` + opts + `}`},
		{"local user sees own email and zone",
			&store.User{ID: "u1", UniqueName: store.Ptr("mason"), Name: store.Ptr("Mason"), Email: store.Ptr("m@example.com"),
				AuthProvider: store.Ptr("LOCAL"), Type: store.Ptr(store.UserTypeAdmin), TimeZone: store.Ptr("America/Los_Angeles"),
				PasswordHash: store.Ptr("$argon2id$x")},
			`{"logged_in":true,"id":"u1","name":"mason","display_name":"Mason","color":"#f52966","auth_type":"local",` + opts +
				`,"email":"m@example.com","type":"ADMIN","time_zone":"America/Los_Angeles"}`},
		{"provider account: no email, type defaults to USER",
			&store.User{ID: "u2", UniqueName: store.Ptr("gg"), Email: store.Ptr("g@example.com"), Avatar: store.Ptr("https://a.test/g"),
				AuthProvider: store.Ptr("GOOGLE")},
			`{"logged_in":true,"id":"u2","name":"gg","color":"#f52966","profile_picture":"https://a.test/g","auth_type":"google",` + opts + `,"type":"USER"}`},
		{"unknown provider leaves auth_type out",
			&store.User{ID: "u3", AuthProvider: store.Ptr("NOPE"), Type: store.Ptr(store.UserTypeAwaitingAccess)},
			`{"logged_in":true,"id":"u3","color":"#f52966",` + opts + `,"type":"AWAITING_ACCESS"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustJSON(t, NewUser(a, c.u)); got != c.want {
				t.Errorf("\n got %s\nwant %s", got, c.want)
			}
		})
	}

	// auth_types is a copy, and [] (not null) with no providers
	r := NewUser(a, nil)
	r.AuthTypes[0] = "changed"
	if a.OAuthProviders[0] != "google" {
		t.Error("NewUser shares the provider slice")
	}
	a.OAuthProviders = nil
	a.MailEnabled = nil
	if got := mustJSON(t, NewUser(a, nil)); got != `{"logged_in":false,"auth_types":[],"local_auth_enabled":true,"registration_enabled":false,"password_reset_enabled":false}` {
		t.Errorf("no providers: %s", got)
	}
}

func newFolder(t *testing.T, a *app.App, key, name string, owner *store.User, parent string, updated time.Time) *store.Folder {
	t.Helper()
	f := &store.Folder{Key: store.Ptr(key), Name: store.Ptr(name), UserID: store.Ptr(owner.ID),
		CreatedAt: time.Date(2026, 12, 30, 0, 21, 9, 0, time.UTC), UpdatedAt: updated}
	if parent != "" {
		f.Parent = store.Ptr(parent)
	}
	if err := a.DB.Insert("folder", f); err != nil {
		t.Fatal(err)
	}
	return a.Store.FolderByKey(key)
}

func pasteIn(t *testing.T, a *app.App, key, folder, visibility string, owner *store.User) {
	t.Helper()
	p := testapp.Paste(t, a, key, key, "c", owner)
	p.Folder = store.Ptr(folder)
	p.Visibility = store.Ptr(visibility)
	if err := a.Store.UpdatePasteRow(p); err != nil {
		t.Fatal(err)
	}
}

func TestNewFolder(t *testing.T) {
	a, owner := newApp(t)
	t0 := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	root := newFolder(t, a, "root0001", "Root", owner, "", t0)
	newFolder(t, a, "child001", "Child", owner, "root0001", t0)
	newFolder(t, a, "grand001", "Grandchild", owner, "child001", t0)
	empty := newFolder(t, a, "empty001", "Empty", owner, "", t0)
	pasteIn(t, a, "pub00001", "root0001", store.VisibilityPublic, owner)
	pasteIn(t, a, "priv0001", "root0001", store.VisibilityPrivate, owner)

	// "created" is always written; fetched lists follow it (as [] when empty)
	head := func(key, name string) string {
		return `{"exists":true,"id":"` + key + `","name":"` + name + `","user_id":"user0001","created":"2026-12-30T00:21:09Z"`
	}
	paste := func(key, vis string) string {
		return `{"exists":true,"id":"` + key + `","content":"c","title":"` + key + `","encrypted":false,"folder":"root0001","user_id":"user0001","visibility":"` + vis +
			`","raw_url":"http://localhost:1234/` + key + `/raw","type":"PASTE","created_at":"2026-12-30T00:21:09Z","tags":[]}`
	}
	cases := []struct {
		name                                 string
		f                                    *store.Folder
		children, subChildren, pastes, privs bool
		want                                 string
	}{
		{"nothing fetched: no lists", root, false, false, false, false, head("root0001", "Root") + `}`},
		{"pastes need children to be fetched", root, false, false, true, true, head("root0001", "Root") + `}`},
		{"children only", root, true, false, false, false,
			head("root0001", "Root") + `,"children":[` + head("child001", "Child") + `}]}`},
		{"children and sub-children", root, true, true, false, false,
			head("root0001", "Root") + `,"children":[` + head("child001", "Child") + `,"children":[` + head("grand001", "Grandchild") + `,"children":[]}]}]}`},
		{"public pastes only", root, true, false, true, false,
			head("root0001", "Root") + `,"children":[` + head("child001", "Child") + `}],"pastes":[` + paste("pub00001", "PUBLIC") + `]}`},
		{"empty folder writes [] for fetched lists", empty, true, true, true, true,
			head("empty001", "Empty") + `,"children":[],"pastes":[]}`},
		{"nil folder", nil, true, true, true, true, `{"exists":false}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := mustJSON(t, NewFolder(a, c.f, c.children, c.subChildren, c.pastes, c.privs))
			if got != c.want {
				t.Errorf("\n got %s\nwant %s", got, c.want)
			}
		})
	}

	// With showPrivate both pastes are listed (newest change first; both have the same time here)
	r := NewFolder(a, root, true, false, true, true)
	if len(r.Pastes) != 2 {
		t.Errorf("owner view lists %d pastes, want 2", len(r.Pastes))
	}
}

func TestFolderTree(t *testing.T) {
	a, owner := newApp(t)
	other := testapp.User(t, a, "user0002", "other")
	t0 := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	newFolder(t, a, "rootA001", "A", owner, "", t0)
	newFolder(t, a, "childA01", "A child", owner, "rootA001", t0)
	newFolder(t, a, "rootB001", "B", owner, "", t0)
	newFolder(t, a, "theirs01", "Theirs", other, "", t0)
	pasteIn(t, a, "privA001", "rootA001", store.VisibilityPrivate, owner)

	if got := mustJSON(t, FolderTree(a, "nobody", true, true, true)); got != `[]` {
		t.Errorf("no folders: %s", got)
	}
	tree := FolderTree(a, owner.ID, true, true, true)
	if len(tree) != 2 {
		t.Fatalf("tree has %d roots, want 2 (other user's left out): %s", len(tree), mustJSON(t, tree))
	}
	byID := map[string]*Folder{}
	for _, f := range tree {
		byID[*f.ID] = f
	}
	a1 := byID["rootA001"]
	if a1 == nil || byID["rootB001"] == nil {
		t.Fatalf("roots: %s", mustJSON(t, tree))
	}
	// The tree is the owner's, so private pastes are listed
	if len(a1.Children) != 1 || *a1.Children[0].ID != "childA01" || len(a1.Pastes) != 1 || a1.Pastes[0].ID != "privA001" {
		t.Errorf("folder A: %s", mustJSON(t, a1))
	}
	// Sub-folders get their own lists when sub-children are fetched
	if c := a1.Children[0]; c.Children == nil || c.Pastes == nil {
		t.Errorf("child lists not fetched: %s", mustJSON(t, c))
	}

	flat := FolderTree(a, owner.ID, false, false, false)
	for _, f := range flat {
		if f.Children != nil || f.Pastes != nil {
			t.Errorf("lists fetched without asking: %s", mustJSON(t, f))
		}
	}
	noSub := FolderTree(a, owner.ID, true, false, true)
	for _, f := range noSub {
		for _, c := range f.Children {
			if c.Children != nil || c.Pastes != nil {
				t.Errorf("sub-children fetched: %s", mustJSON(t, c))
			}
		}
	}
}
