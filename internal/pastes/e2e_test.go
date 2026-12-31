package pastes

// End-to-end tests of the paste routes on a real router and database (a fresh SQLite file per server; set
// PASTEFY_TEST_MYSQL=<database> to use that MariaDB/MySQL database on 127.0.0.1 with user pastefy/pastefy instead —
// its paste tables are emptied first). They port the paste, file, comment, tag and star parts of the Java fork's
// shell tests (api_test*.sh, anon_tags_test.sh, admin_visibility_test.sh).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

type testServer struct {
	t    *testing.T
	a    *app.App
	srv  *httptest.Server
	dir  string
	keys map[string]string // user id -> API key
}

const testIndexHTML = `<!DOCTYPE html><html><head><meta charset="UTF-8"><title>Pastefy</title>
<!--META_TAGS--><meta name="description" content="Pastefy"><!--META_TAGS_END-->
</head><body><div id="app"></div></body></html>`

// newTestServer starts the paste routes with the given extra environment (NAME=value).
func newTestServer(t *testing.T, env ...string) *testServer {
	t.Helper()
	dir := t.TempDir()
	base := []string{"SERVER_NAME=http://pastefy.test", "PASTEFY_UPLOAD_DIR=" + filepath.Join(dir, "uploads")}
	if db := os.Getenv("PASTEFY_TEST_MYSQL"); db != "" {
		base = append(base, "DATABASE_DRIVER=mysql", "DATABASE_HOST=127.0.0.1", "DATABASE_NAME="+db, "DATABASE_USER=pastefy", "DATABASE_PASSWORD=pastefy")
	} else {
		base = append(base, "DATABASE_DRIVER=sqlite", "DATABASE_FILE="+filepath.Join(dir, "test.sqlite"))
	}
	cfg := config.Load("", append(base, env...), func(m string) { t.Log(m) })
	a, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate(true); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PASTEFY_TEST_MYSQL") != "" {
		for _, tb := range []string{"pastes", "paste_tags", "paste_comments", "paste_files", "paste_stars", "tag_listing", "public_paste_engagements", "auth_keys", "users"} {
			a.DB.Exec("DELETE FROM " + store.T(tb))
		}
	}
	a.SetupMiddleware()
	Register(a)
	a.SetupWeb(fstest.MapFS{
		"index.html":  {Data: []byte(testIndexHTML)},
		"favicon.ico": {Data: []byte("icon")},
	}, nil)
	a.RunBeforeServe()
	ts := &testServer{t: t, a: a, srv: httptest.NewServer(a.Router), dir: dir, keys: map[string]string{}}
	t.Cleanup(func() {
		ts.srv.Close()
		time.Sleep(50 * time.Millisecond) // let background engagement updates finish
		a.DB.Close()
	})
	return ts
}

// user creates a user with an API key and returns the user's id.
func (ts *testServer) user(name, userType string) string {
	ts.t.Helper()
	u := ts.a.Store.NewUser()
	u.Name, u.UniqueName, u.Type = store.Ptr("Name of "+name), store.Ptr(name), store.Ptr(userType)
	u.AuthID, u.AuthProvider = store.Ptr(name), store.Ptr("LOCAL")
	if err := ts.a.Store.SaveUser(u); err != nil {
		ts.t.Fatal(err)
	}
	k := store.NewAuthKey(u.ID, store.AuthKeyAPI)
	if err := ts.a.Store.SaveAuthKey(k); err != nil {
		ts.t.Fatal(err)
	}
	ts.keys[u.ID] = *k.Key
	return u.ID
}

type result struct {
	status int
	header http.Header
	body   []byte
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("not a JSON object (%d): %s", r.status, r.body)
	}
	return m
}

func (r result) list(t *testing.T) []map[string]any {
	t.Helper()
	var l []map[string]any
	if err := json.Unmarshal(r.body, &l); err != nil {
		t.Fatalf("not a JSON list (%d): %s", r.status, r.body)
	}
	return l
}

// do sends a request; user is a user id ("" for signed out); body is JSON-encoded unless it is a string or []byte.
func (ts *testServer) do(method, path, user string, body any, headers ...string) result {
	ts.t.Helper()
	var rd io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case string:
		rd, ct = strings.NewReader(b), "application/json"
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd, ct = bytes.NewReader(j), "application/json"
	}
	req, _ := http.NewRequest(method, ts.srv.URL+path, rd)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+ts.keys[user])
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if strings.EqualFold(headers[i], "Host") {
			req.Host = headers[i+1]
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return result{res.StatusCode, res.Header, b}
}

type formFile struct {
	field, name, contentType string
	data                     []byte
}

// multipartBody builds a multipart/form-data body from fields (name, value pairs) and files.
func multipartBody(fields []string, files ...formFile) ([]byte, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for i := 0; i+1 < len(fields); i += 2 {
		w.WriteField(fields[i], fields[i+1])
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, f.field, f.name))
		if f.contentType != "" {
			h.Set("Content-Type", f.contentType)
		}
		p, _ := w.CreatePart(h)
		p.Write(f.data)
	}
	w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

func (ts *testServer) upload(user string, fields []string, files ...formFile) result {
	ts.t.Helper()
	body, ct := multipartBody(fields, files...)
	return ts.do("POST", "/api/v2/paste/file", user, body, "Content-Type", ct)
}

func (ts *testServer) create(user string, body map[string]any) string {
	ts.t.Helper()
	r := ts.do("POST", "/api/v2/paste", user, body)
	if r.status != 200 {
		ts.t.Fatalf("create: %d %s", r.status, r.body)
	}
	return r.json(ts.t)["paste"].(map[string]any)["id"].(string)
}

// expect fails the test when got != want.
func expect(t *testing.T, name string, got, want any) {
	t.Helper()
	if sp(got) != sp(want) {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

// sp joins values with spaces.
func sp(v ...any) string { return strings.TrimSuffix(fmt.Sprintln(v...), "\n") }

func pasteOf(t *testing.T, r result) map[string]any {
	t.Helper()
	m := r.json(t)
	if p, ok := m["paste"].(map[string]any); ok {
		return p
	}
	return m
}

// rawStatus sends a hand-written HTTP request (for headers net/http won't send) and returns the status code.
func rawStatus(t *testing.T, base, request string) int {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, request)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

var isoUTC = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`)

func TestE2EPastes(t *testing.T) {
	ts := newTestServer(t)
	u1 := ts.user("alice", store.UserTypeUser)
	u2 := ts.user("bob", store.UserTypeUser)
	admin := ts.user("root", store.UserTypeAdmin)
	blocked := ts.user("blocked", store.UserTypeBlocked)

	// Create: defaults and options
	r := ts.do("POST", "/api/v2/paste", "", map[string]any{"title": "a.txt", "content": "hello"})
	p := pasteOf(t, r)
	expect(t, "JSON paste defaults to PUBLIC", p["visibility"], "PUBLIC")
	expect(t, "type", p["type"], "PASTE")
	expect(t, "anonymous paste has no user", p["user_id"], nil)
	expect(t, "created_at is ISO UTC", isoUTC.MatchString(p["created_at"].(string)), true)
	expect(t, "raw_url", p["raw_url"], "http://pastefy.test/"+p["id"].(string)+"/raw")
	anon := p["id"].(string)

	r = ts.do("POST", "/api/v2/paste", u1, map[string]any{"title": "t.txt", "content": "line1\nline2", "tags": []string{"go", "java"}, "expire_at": "2031-01-01T19:04:05-08:00"})
	p = pasteOf(t, r)
	expect(t, "signed-in paste owner", p["user_id"], u1)
	expect(t, "owner shown", p["user"].(map[string]any)["name"], "alice")
	expect(t, "starred shown when signed in", p["starred"], false)
	expect(t, "expiry with offset stored as the same instant", p["expire_at"], "2031-01-02T03:04:05Z")
	expect(t, "tags", p["tags"], []any{"go", "java"})
	pid := p["id"].(string)

	expect(t, "explicit UNLISTED", pasteOf(t, ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "visibility": "UNLISTED"}))["visibility"], "UNLISTED")
	expect(t, "visibility null reads as UNLISTED", pasteOf(t, ts.do("POST", "/api/v2/paste", "", `{"content":"x","visibility":null}`))["visibility"], "UNLISTED")
	expect(t, "Z expiry", pasteOf(t, ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "expire_at": "2031-01-02T03:04:05Z"}))["expire_at"], "2031-01-02T03:04:05Z")
	expect(t, "short expiry ignored", pasteOf(t, ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "expire_at": "soon"}))["expire_at"], nil)
	r = ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "expire_at": "not a date at all!"})
	expect(t, "unreadable expiry -> 400", r.status, 400)
	r = ts.do("POST", "/api/v2/paste", "", map[string]any{"title": "x"})
	expect(t, "missing content -> 400 ValidationException", sp(r.status, r.json(t)["exception"], r.json(t)["message"]), "400 ValidationException <nil>")
	expect(t, "unknown visibility -> 400", ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "visibility": "SECRET"}).status, 400)
	r = ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "x", "type": "FILE"})
	expect(t, "type FILE refused", sp(r.status, r.json(t)["message"]), "400 Upload files with POST /api/v2/paste/file")
	expect(t, "blocked user can't create", ts.do("POST", "/api/v2/paste", blocked, map[string]any{"content": "x"}).status, 401)
	fork := pasteOf(t, ts.do("POST", "/api/v2/paste", u2, map[string]any{"content": "f", "forked_from": pid, "folder": "nope"}))
	expect(t, "forked_from kept", fork["forked_from"], pid)
	expect(t, "unknown folder ignored", fork["folder"], nil)
	expect(t, "unknown fork source ignored", pasteOf(t, ts.do("POST", "/api/v2/paste", "", map[string]any{"content": "f", "forked_from": "zzzzzzzz"}))["forked_from"], nil)

	priv := ts.create(u1, map[string]any{"content": "secret", "visibility": "PRIVATE"})

	// Get
	expect(t, "get", pasteOf(t, ts.do("GET", "/api/v2/paste/"+pid, "", nil))["content"], "line1\nline2")
	expect(t, "missing -> 404", ts.do("GET", "/api/v2/paste/zzzzzzzz", "", nil).status, 404)
	expect(t, "private hidden from others", ts.do("GET", "/api/v2/paste/"+priv, u2, nil).status, 403)
	expect(t, "private hidden from signed-out", ts.do("GET", "/api/v2/paste/"+priv, "", nil).status, 403)
	expect(t, "owner sees private", ts.do("GET", "/api/v2/paste/"+priv, u1, nil).status, 200)
	long := ts.create("", map[string]any{"content": strings.Repeat("x", 400)})
	expect(t, "shorten_content", len(pasteOf(t, ts.do("GET", "/api/v2/paste/"+long+"?shorten_content=true", "", nil))["content"].(string)), 303)

	// Raw
	r = ts.do("GET", "/"+pid+"/raw", "", nil)
	expect(t, "raw", sp(r.status, string(r.body), r.header.Get("Content-Type")), "200 line1\nline2 text/plain; charset=utf-8")
	r = ts.do("GET", "/zzzzzzzz/raw", "", nil)
	expect(t, "raw missing", sp(r.status, string(r.body)), "404 404 - Paste not found")
	expect(t, "raw private", ts.do("GET", "/"+priv+"/raw", "", nil).status, 403)
	expect(t, "raw private owner", string(ts.do("GET", "/"+priv+"/raw", u1, nil).body), "secret")
	multi := ts.create("", map[string]any{"type": "MULTI_PASTE", "content": `[{"name":"a.txt","contents":"AAA"},{"name":"b.txt","contents":"BBB"}]`})
	expect(t, "raw part", string(ts.do("GET", "/"+multi+"/raw?part=b.txt", "", nil).body), "BBB")
	r = ts.do("GET", "/"+multi+"/raw?part=c.txt", "", nil)
	expect(t, "raw unknown part", sp(r.status, string(r.body)), "404 404 - Part not found")

	// Edit
	expect(t, "signed-out edit", ts.do("PUT", "/api/v2/paste/"+pid, "", map[string]any{"title": "x"}).status, 401)
	expect(t, "other user edit", ts.do("PUT", "/api/v2/paste/"+pid, u2, map[string]any{"title": "x"}).status, 403)
	expect(t, "edit missing", ts.do("PUT", "/api/v2/paste/zzzzzzzz", u1, map[string]any{"title": "x"}).status, 404)
	expect(t, "owner edit", ts.do("PUT", "/api/v2/paste/"+pid, u1, map[string]any{"title": "renamed", "content": "new", "tags": []string{"java", "rust"}}).status, 200)
	p = pasteOf(t, ts.do("GET", "/api/v2/paste/"+pid, "", nil))
	expect(t, "edit applied", sp(p["title"], p["content"], p["tags"]), "renamed new [java rust]")
	expect(t, "text paste can't become a file", ts.do("PUT", "/api/v2/paste/"+pid, u1, map[string]any{"type": "FILE"}).status, 400)
	expect(t, "edit bad visibility", ts.do("PUT", "/api/v2/paste/"+pid, u1, map[string]any{"visibility": "NOPE"}).status, 400)
	expect(t, "edit unreadable expiry", ts.do("PUT", "/api/v2/paste/"+pid, u1, map[string]any{"expire_at": "not a date at all!"}).status, 400)

	// Admin visibility changes (admin_visibility_test.sh)
	anonUnl := ts.create("", map[string]any{"title": "anon.txt", "content": "x", "visibility": "UNLISTED"})
	vis := func(id string) any { return pasteOf(t, ts.do("GET", "/api/v2/paste/"+id, admin, nil))["visibility"] }
	expect(t, "admin: anonymous paste -> PUBLIC", sp(ts.do("PUT", "/api/v2/paste/"+anonUnl, admin, map[string]any{"visibility": "PUBLIC"}).status, vis(anonUnl)), "200 PUBLIC")
	found := false
	for _, x := range ts.do("GET", "/api/v2/public-pastes/latest?page_limit=50", "", nil).list(t) {
		found = found || x["id"] == anonUnl
	}
	expect(t, "now on the public list", found, true)
	r = ts.do("PUT", "/api/v2/paste/"+anonUnl, admin, map[string]any{"visibility": "PRIVATE"})
	expect(t, "admin: ownerless paste can't be private", sp(r.status, strings.Contains(string(r.body), "no owner"), vis(anonUnl)), "400 true PUBLIC")
	expect(t, "admin: user's paste -> PRIVATE", ts.do("PUT", "/api/v2/paste/"+pid, admin, map[string]any{"visibility": "PRIVATE"}).status, 200)
	// As in the Java server, only the owner opens a private paste, admins included
	expect(t, "admin can't open it", ts.do("GET", "/api/v2/paste/"+pid, admin, nil).status, 403)
	expect(t, "owner sees own private paste", pasteOf(t, ts.do("GET", "/api/v2/paste/"+pid, u1, nil))["visibility"], "PRIVATE")
	expect(t, "admin: back to PUBLIC", ts.do("PUT", "/api/v2/paste/"+pid, admin, map[string]any{"visibility": "PUBLIC"}).status, 200)
	expect(t, "non-admin can't change someone else's", ts.do("PUT", "/api/v2/paste/"+anonUnl, u2, map[string]any{"visibility": "UNLISTED"}).status, 403)

	// Lists: signed-out sees public pastes only; the owner sees their private one; admins see everything
	ids := func(user string) map[string]bool {
		m := map[string]bool{}
		for _, x := range ts.do("GET", "/api/v2/paste?page_limit=100", user, nil).list(t) {
			m[x["id"].(string)] = true
		}
		return m
	}
	expect(t, "list hides private from signed-out", ids("")[priv], false)
	expect(t, "list shows anon public", ids("")[anon], true)
	expect(t, "owner lists own private", ids(u1)[priv], true)
	expect(t, "admin lists private", ids(admin)[priv], true)
	expect(t, "other user doesn't list private", ids(u2)[priv], false)

	// Delete (api_test.sh)
	expect(t, "non-admin can't delete someone else's", ts.do("DELETE", "/api/v2/paste/"+pid, u2, nil).status, 403)
	expect(t, "signed-out can't delete", ts.do("DELETE", "/api/v2/paste/"+pid, "", nil).status, 401)
	expect(t, "admin deletes anonymous paste", ts.do("DELETE", "/api/v2/paste/"+anon, admin, nil).status, 200)
	expect(t, "deleted paste is gone", ts.do("GET", "/api/v2/paste/"+anon, "", nil).status, 404)
	expect(t, "owner deletes", ts.do("DELETE", "/api/v2/paste/"+pid, u1, nil).status, 200)
	expect(t, "tags removed with the paste", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_tags` WHERE `paste` = ?", pid), 0)

	// Deprecated and admin-only routes
	expect(t, "friend", ts.do("POST", "/api/v2/paste/"+multi+"/friend", u1, map[string]any{"friend": "x"}).json(t)["exception"], "RuntimeException")
	expect(t, "AI analysis needs admin", ts.do("POST", "/api/v2/paste/"+multi+"/ai-analysis", u1, nil).status, 403)
	expect(t, "AI analysis with AI off", ts.do("POST", "/api/v2/paste/"+multi+"/ai-analysis", admin, nil).status, 500)
}

func TestE2ETagsAndStars(t *testing.T) {
	ts := newTestServer(t)
	u1 := ts.user("alice", store.UserTypeUser)
	u2 := ts.user("bob", store.UserTypeUser)
	tp := ts.create("", map[string]any{"title": "t.txt", "content": "tag me"})
	tags := func(id, user string, list ...string) result {
		return ts.do("PUT", "/api/v2/paste/"+id+"/tags", user, map[string]any{"tags": list})
	}
	expect(t, "signed-out can't edit tags (default)", tags(tp, "", "x").status, 401)
	r := ts.do("PUT", "/api/v2/paste/"+tp+"/tags", u1, map[string]any{"tags": []string{"java", " java ", "this-tag-is-way-longer-than-thirty-characters", ""}})
	expect(t, "trimmed, deduped, capped at 30", r.json(t)["tags"], []any{"java", "this-tag-is-way-longer-than-th"})
	expect(t, "tags visible on paste", pasteOf(t, ts.do("GET", "/api/v2/paste/"+tp, "", nil))["tags"], []any{"java", "this-tag-is-way-longer-than-th"})
	expect(t, "replace", tags(tp, u2, "python").json(t)["tags"], []any{"python"})
	expect(t, "tag count of removed tag", ts.a.DB.Count("SELECT `paste_count` FROM `pastefy_tag_listing` WHERE `tag` = 'java'"), 0)
	expect(t, "tag count of new tag", ts.a.DB.Count("SELECT `paste_count` FROM `pastefy_tag_listing` WHERE `tag` = 'python'"), 1)
	expect(t, "clear", ts.do("PUT", "/api/v2/paste/"+tp+"/tags", u2, map[string]any{"tags": []string{}}).json(t)["tags"], []any{})
	expect(t, "missing tag list", ts.do("PUT", "/api/v2/paste/"+tp+"/tags", u2, map[string]any{}).status, 400)
	unl := ts.create(u2, map[string]any{"content": "u", "visibility": "UNLISTED"})
	prv := ts.create(u2, map[string]any{"content": "p", "visibility": "PRIVATE"})
	expect(t, "other user can't tag unlisted", tags(unl, u1, "x").status, 403)
	expect(t, "other user can't tag private (hidden)", tags(prv, u1, "x").status, 404)
	expect(t, "owner tags unlisted", tags(unl, u2, "mine").json(t)["tags"], []any{"mine"})
	expect(t, "owner tags private", tags(prv, u2, "secret").json(t)["tags"], []any{"secret"})
	expect(t, "missing paste", tags("zzzzzzzz", u2, "x").status, 404)

	// Stars
	expect(t, "signed-out can't star", ts.do("POST", "/api/v2/paste/"+tp+"/star", "", nil).status, 401)
	expect(t, "star", ts.do("POST", "/api/v2/paste/"+tp+"/star", u1, nil).status, 200)
	expect(t, "star twice", ts.do("POST", "/api/v2/paste/"+tp+"/star", u1, nil).status, 200)
	expect(t, "one star stored", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_stars` WHERE `paste` = ?", tp), 1)
	expect(t, "starred", pasteOf(t, ts.do("GET", "/api/v2/paste/"+tp, u1, nil))["starred"], true)
	expect(t, "not starred by others", pasteOf(t, ts.do("GET", "/api/v2/paste/"+tp, u2, nil))["starred"], false)
	expect(t, "starred unlisted paste appears in the starrer's list", func() bool {
		ts.do("POST", "/api/v2/paste/"+unl+"/star", u1, nil)
		for _, x := range ts.do("GET", "/api/v2/paste?page_limit=100", u1, nil).list(t) {
			if x["id"] == unl {
				return true
			}
		}
		return false
	}(), true)
	expect(t, "can't star someone else's private paste", ts.do("POST", "/api/v2/paste/"+prv+"/star", u1, nil).status, 403)
	expect(t, "unstar", ts.do("DELETE", "/api/v2/paste/"+tp+"/star", u1, nil).status, 200)
	expect(t, "unstarred", pasteOf(t, ts.do("GET", "/api/v2/paste/"+tp, u1, nil))["starred"], false)
	time.Sleep(100 * time.Millisecond)
	expect(t, "engagement: +20 -20 and views", ts.a.Store.EngagementScore(ts.a.Store.PasteByKey(tp)) >= 0, true)
}

func TestE2EAnonymousTagEditing(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_ANONYMOUS_TAG_EDITING=true")
	u := ts.user("alice", store.UserTypeUser)
	pub := ts.create(u, map[string]any{"title": "pub", "content": "a", "visibility": "PUBLIC"})
	unl := ts.create(u, map[string]any{"title": "unl", "content": "b", "visibility": "UNLISTED"})
	prv := ts.create(u, map[string]any{"title": "prv", "content": "c", "visibility": "PRIVATE"})
	tags := func(id, user, tag string) int {
		return ts.do("PUT", "/api/v2/paste/"+id+"/tags", user, map[string]any{"tags": []string{tag}}).status
	}
	expect(t, "signed-out edit on public allowed", tags(pub, "", "anon2"), 200)
	expect(t, "tag applied", pasteOf(t, ts.do("GET", "/api/v2/paste/"+pub, "", nil))["tags"], []any{"anon2"})
	expect(t, "signed-out edit on unlisted refused", tags(unl, "", "anon3"), 403)
	expect(t, "signed-out edit on private hidden", tags(prv, "", "anon4"), 404)
	codes := map[int]int{}
	for i := 0; i < 30; i++ {
		codes[tags(pub, "", sp("r", i))]++
	}
	expect(t, "no rate limit: 30 signed-out edits all succeed", codes, map[int]int{200: 30})
	expect(t, "signed-in user still edits", tags(pub, u, "signed2"), 200)

	lr := newTestServer(t, "PASTEFY_ANONYMOUS_TAG_EDITING=true", "PASTEFY_LOGIN_REQUIRED=true")
	lu := lr.user("carol", store.UserTypeUser)
	lp := lr.create(lu, map[string]any{"content": "a"})
	expect(t, "signed-out edit refused when reading needs sign-in", lr.do("PUT", "/api/v2/paste/"+lp+"/tags", "", map[string]any{"tags": []string{"x"}}).status, 401)
	expect(t, "signed-out raw refused when reading needs sign-in", lr.do("GET", "/"+lp+"/raw", "", nil).status, 401)
	expect(t, "signed-in user can read", lr.do("GET", "/"+lp+"/raw", lu, nil).status, 200)
}

func TestE2EComments(t *testing.T) {
	ts := newTestServer(t)
	u1 := ts.user("alice", store.UserTypeUser)
	u2 := ts.user("bob", store.UserTypeUser)
	u3 := ts.user("carol", store.UserTypeUser)
	admin := ts.user("root", store.UserTypeAdmin)
	pid := ts.create(u1, map[string]any{"content": "a\nb\nc\nd\ne"})
	priv := ts.create(u1, map[string]any{"content": "p", "visibility": "PRIVATE"})
	post := func(user string, body map[string]any) result {
		return ts.do("POST", "/api/v2/paste/"+pid+"/comments", user, body)
	}
	expect(t, "signed-out can't comment", post("", map[string]any{"content": "x"}).status, 401)
	c1 := post(u1, map[string]any{"content": "  nice  ", "line_from": 2, "line_to": 3}).json(t)
	expect(t, "content trimmed", c1["content"], "nice")
	expect(t, "created_at ISO", isoUTC.MatchString(c1["created_at"].(string)), true)
	expect(t, "replies empty", c1["replies"], []any{})
	expect(t, "user", c1["user"].(map[string]any)["name"], "alice")
	id1 := int(c1["id"].(float64))
	reply := post(u2, map[string]any{"content": "reply", "parent_id": id1, "line_from": 2}).json(t)
	expect(t, "reply parent", reply["parent_id"], float64(id1))
	nested := post(u3, map[string]any{"content": "nested", "parent_id": reply["id"], "line_from": 2}).json(t)
	expect(t, "reply to a reply goes under the top comment", nested["parent_id"], float64(id1))
	time.Sleep(1100 * time.Millisecond) // created_at has seconds precision
	c2 := post(u2, map[string]any{"content": "second", "line_from": 5}).json(t)

	for body, msg := range map[string]string{
		`{"content":"   "}`:             "Comment content is required",
		`{}`:                            "Comment content is required",
		`{"content":"x","line_to":3}`:   "line_to requires line_from",
		`{"content":"x","line_from":0}`: "line_from must be positive",
		`{"content":"x","line_from":5,"line_to":3}`:       "line_to must not be smaller than line_from",
		`{"content":"x","line_from":1,"line_to":1001}`:    "Comment line ranges must not exceed 1000 lines",
		`{"content":"` + strings.Repeat("x", 2001) + `"}`: "Comment content must not exceed 2000 characters",
	} {
		r := ts.do("POST", "/api/v2/paste/"+pid+"/comments", u1, body)
		expect(t, "comment refused: "+msg, sp(r.status, r.json(t)["message"]), "400 "+msg)
	}
	expect(t, "unknown parent", post(u1, map[string]any{"content": "x", "parent_id": 999999}).status, 404)
	expect(t, "comment on someone else's private paste", ts.do("POST", "/api/v2/paste/"+priv+"/comments", u2, map[string]any{"content": "x"}).status, 403)

	l := ts.do("GET", "/api/v2/paste/"+pid+"/comments", "", nil).list(t)
	expect(t, "top-level comments newest first", sp(len(l), l[0]["content"], l[1]["content"]), "2 second nice")
	expect(t, "replies under the top comment, oldest first", sp(len(l[1]["replies"].([]any)), l[1]["replies"].([]any)[0].(map[string]any)["content"]), "2 reply")
	expect(t, "paging", ts.do("GET", "/api/v2/paste/"+pid+"/comments?page=2&page_limit=1", "", nil).list(t)[0]["content"], "nice")
	expect(t, "by line", len(ts.do("GET", "/api/v2/paste/"+pid+"/comments?line=5", "", nil).list(t)), 1)
	expect(t, "bad page falls back to 1", len(ts.do("GET", "/api/v2/paste/"+pid+"/comments?page=abc", "", nil).list(t)), 2)
	expect(t, "private paste comments hidden", ts.do("GET", "/api/v2/paste/"+priv+"/comments", "", nil).status, 403)
	expect(t, "missing paste", ts.do("GET", "/api/v2/paste/zzzzzzzz/comments", "", nil).status, 404)

	m := ts.do("GET", "/api/v2/paste/"+pid+"/comments/markers", "", nil).list(t)
	expect(t, "markers per line", len(m), 2)
	expect(t, "line 2: two profiles shown, one more counted", sp(m[0]["line"], len(m[0]["profiles"].([]any)), m[0]["additional_profiles"]), "2 2 1")
	expect(t, "line 5", sp(m[1]["line"], len(m[1]["profiles"].([]any)), m[1]["additional_profiles"]), "5 1 0")

	del := func(user string, id any) int {
		return ts.do("DELETE", fmt.Sprintf("/api/v2/paste/%s/comments/%v", pid, id), user, nil).status
	}
	expect(t, "other user can't delete", del(u3, c2["id"]), 403)
	expect(t, "not a number", del(u1, "abc"), 404)
	expect(t, "paste owner deletes a comment", del(u1, c2["id"]), 200)
	expect(t, "admin deletes a comment with its replies", del(admin, id1), 200)
	expect(t, "replies deleted too", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_comments` WHERE `paste` = ?", pid), 0)
}

func TestE2EUploads(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_UPLOAD_MAX_SIZE=1KB")
	u := ts.user("alice", store.UserTypeUser)
	hello := []byte("hello file\n")
	sha := "702b7d2e4b28c4f3ef1434bd2333a83427796a9007fb2a23248becd4d51a3e7f"
	folder := store.NewFolder()
	folder.Name, folder.UserID = store.Ptr("f"), store.Ptr(u)
	if err := ts.a.Store.SaveFolder(folder); err != nil {
		t.Fatal(err)
	}

	r := ts.upload(u, []string{"title", "My notes", "visibility", "UNLISTED", "tags", "notes, demo,notes", "folder", *folder.Key, "expire_at", "2031-01-02T03:04:05Z"},
		formFile{"file", "hello.txt", "text/plain; charset=utf-8", hello})
	p := pasteOf(t, r)
	fid := p["id"].(string)
	expect(t, "upload", sp(r.status, p["type"], p["title"], p["visibility"], p["folder"] == *folder.Key, p["expire_at"], p["tags"]), "200 FILE My notes UNLISTED true 2031-01-02T03:04:05Z [notes demo]")
	f := p["file"].(map[string]any)
	expect(t, "file info", sp(f["name"], f["size"], f["sha256"], f["content_type"], f["previewable"]), "hello.txt 11 "+sha+" text/plain false")
	expect(t, "download url", f["download_url"], "http://pastefy.test/api/v2/paste/"+fid+"/file")
	expect(t, "file paste has empty content", pasteOf(t, ts.do("GET", "/api/v2/paste/"+fid, "", nil))["content"], "")

	r = ts.do("GET", "/api/v2/paste/"+fid+"/file", "", nil)
	expect(t, "download bytes", string(r.body), string(hello))
	expect(t, "download headers", sp(r.header.Get("Content-Disposition"), "|", r.header.Get("Content-Type"), "|", r.header.Get("X-Content-Type-Options"), "|", r.header.Get("Content-Security-Policy"), "|", r.header.Get("Cache-Control"), "|", r.header.Get("Content-Length")),
		`attachment; filename="hello.txt"; filename*=UTF-8''hello.txt | application/octet-stream | nosniff | default-src 'none'; frame-ancestors 'none'; sandbox | private, no-cache | 11`)
	r = ts.do("GET", "/"+fid+"/raw", "", nil)
	expect(t, "raw URL is a download", sp(string(r.body), strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment")), string(hello)+" true")
	stored := filepath.Join(ts.dir, "uploads", "files", strings.ToLower(fid[:2]), fid)
	got, err := os.ReadFile(stored)
	expect(t, "stored under the upload directory", sp(err, string(got)), "<nil> "+string(hello))
	st, _ := os.Stat(filepath.Join(ts.dir, "uploads"))
	expect(t, "upload directory is owner-only", fmt.Sprintf("%o", st.Mode().Perm()), "700")

	// Images and risky types
	pngData := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	img := pasteOf(t, ts.upload("", nil, formFile{"file", "dot.png", "image/png", pngData}))
	expect(t, "anonymous upload", img["user_id"], nil)
	expect(t, "PNG previewable", sp(img["file"].(map[string]any)["previewable"], img["file"].(map[string]any)["content_type"]), "true image/png")
	r = ts.do("GET", "/api/v2/paste/"+img["id"].(string)+"/file?inline=true", "", nil)
	expect(t, "PNG inline", sp(r.header.Get("Content-Type"), strings.HasPrefix(r.header.Get("Content-Disposition"), "inline;")), "image/png true")
	for _, c := range []struct{ name, ct, data string }{
		{"evil.html", "text/html", "<html><script>alert(1)</script></html>"},
		{"x.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`},
	} {
		id := pasteOf(t, ts.upload("", nil, formFile{"file", c.name, c.ct, []byte(c.data)}))["id"].(string)
		r = ts.do("GET", "/api/v2/paste/"+id+"/file?inline=true", "", nil)
		expect(t, c.name+" never inline", sp(r.header.Get("Content-Type"), strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment;")), "application/octet-stream true")
	}
	gif := pasteOf(t, ts.upload("", nil, formFile{"file", "fake.gif", "image/gif", []byte("GIF89a<script>alert(1)</script>")}))["id"].(string)
	expect(t, "GIF magic served as image/gif only", ts.do("GET", "/api/v2/paste/"+gif+"/file?inline=true", "", nil).header.Get("Content-Type"), "image/gif")

	// Names
	expect(t, "path stripped", pasteOf(t, ts.upload("", nil, formFile{"file", "../../etc/passwd", "", []byte("x")}))["file"].(map[string]any)["name"], "passwd")
	un := pasteOf(t, ts.upload("", nil, formFile{"file", "résumé 日本.txt", "", []byte("x")}))
	expect(t, "UTF-8 name kept", un["file"].(map[string]any)["name"], "résumé 日本.txt")
	expect(t, "UTF-8 name in Content-Disposition", strings.Contains(ts.do("GET", "/api/v2/paste/"+un["id"].(string)+"/file", "", nil).header.Get("Content-Disposition"), "filename*=UTF-8''r%C3%A9sum%C3%A9%20%E6%97%A5%E6%9C%AC.txt"), true)

	// Size limits and bad requests (limit 1 KB here)
	expect(t, "exactly the limit accepted", ts.upload("", nil, formFile{"file", "exact", "", bytes.Repeat([]byte("a"), 1024)}).status, 200)
	r = ts.upload("", nil, formFile{"file", "over", "", bytes.Repeat([]byte("a"), 1025)})
	expect(t, "one byte over -> 413 naming the limit", sp(r.status, r.json(t)["message"]), "413 The file is larger than this server's limit of 1 KB")
	big, ct := multipartBody(nil, formFile{"file", "big", "", bytes.Repeat([]byte("a"), 200*1024)})
	req, _ := http.NewRequest("POST", ts.srv.URL+"/api/v2/paste/file", io.MultiReader(bytes.NewReader(big))) // no length: chunked
	req.Header.Set("Content-Type", ct)
	res, err := http.DefaultClient.Do(req)
	if err == nil {
		expect(t, "over-limit chunked upload -> 413", res.StatusCode, 413)
		res.Body.Close()
	}
	expect(t, "huge Content-Length -> 413 before reading", rawStatus(t, ts.srv.URL, "POST /api/v2/paste/file HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: 99999999999\r\n\r\n"), 413)
	r = ts.upload("", nil, formFile{"file", "empty", "", nil})
	expect(t, "empty file", sp(r.status, r.json(t)["message"]), "400 The file is empty")
	r = ts.upload("", []string{"title", "x"})
	expect(t, "missing file field", sp(r.status, r.json(t)["message"]), `400 Choose a file to upload (form field "file")`)
	r = ts.do("POST", "/api/v2/paste/file", "", map[string]any{})
	expect(t, "JSON body refused", sp(r.status, r.json(t)["message"]), `400 Send the file as multipart/form-data in a field named "file"`)
	expect(t, "bad visibility", ts.upload("", []string{"visibility", "SECRET"}, formFile{"file", "a", "", []byte("x")}).status, 400)
	r = ts.upload("", nil, formFile{"file", "a", "", []byte("x")}, formFile{"file", "b", "", []byte("y")})
	expect(t, "two files", sp(r.status, r.json(t)["message"]), "400 Upload one file at a time")
	expect(t, "unreadable expiry", ts.upload("", []string{"expire_at", "nope"}, formFile{"file", "a", "", []byte("x")}).status, 400)
	expect(t, "field too long", ts.upload("", []string{"title", strings.Repeat("x", 17000)}, formFile{"file", "a", "", []byte("x")}).status, 400)
	time.Sleep(50 * time.Millisecond)
	tmp, _ := os.ReadDir(filepath.Join(ts.dir, "uploads", "tmp"))
	expect(t, "no partial uploads left in tmp", len(tmp), 0)

	// Privacy and editing
	pr := pasteOf(t, ts.upload(u, []string{"visibility", "PRIVATE"}, formFile{"file", "hello.txt", "", hello}))["id"].(string)
	expect(t, "private file hidden", ts.do("GET", "/api/v2/paste/"+pr+"/file", "", nil).status, 403)
	expect(t, "private file hidden on raw URL", ts.do("GET", "/"+pr+"/raw", "", nil).status, 403)
	r = ts.do("GET", "/api/v2/paste/"+pr+"/file", u, nil)
	expect(t, "owner downloads private file, no-store", sp(r.status, r.header.Get("Cache-Control")), "200 private, no-store")
	expect(t, "owner edits title and tags", ts.do("PUT", "/api/v2/paste/"+fid, u, map[string]any{"title": "renamed", "tags": []string{"a"}}).status, 200)
	p = pasteOf(t, ts.do("GET", "/api/v2/paste/"+fid, "", nil))
	expect(t, "edit applied, file kept", sp(p["title"], p["tags"], p["file"].(map[string]any)["name"]), "renamed [a] hello.txt")
	for _, body := range []map[string]any{{"content": "new"}, {"type": "PASTE"}, {"encrypted": true}} {
		expect(t, sp("file paste edit refused ", body), ts.do("PUT", "/api/v2/paste/"+fid, u, body).status, 400)
	}
	expect(t, "tag editor on file pastes", ts.do("PUT", "/api/v2/paste/"+fid+"/tags", u, map[string]any{"tags": []string{"x", "y"}}).json(t)["tags"], []any{"x", "y"})
	expect(t, "text paste has no file", ts.do("GET", "/api/v2/paste/"+ts.create("", map[string]any{"content": "x"})+"/file", "", nil).status, 404)
	expect(t, "owner deletes file paste", ts.do("DELETE", "/api/v2/paste/"+fid, u, nil).status, 200)
	_, err = os.Stat(stored)
	expect(t, "file removed from disk", os.IsNotExist(err), true)
	expect(t, "file row removed", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_files` WHERE `paste` = ?", fid), 0)
	expect(t, "deleted file download", ts.do("GET", "/api/v2/paste/"+fid+"/file", "", nil).status, 404)

	// Expiry removes the file
	exp := pasteOf(t, ts.upload("", nil, formFile{"file", "hello.txt", "", hello}))["id"].(string)
	expPath := filepath.Join(ts.dir, "uploads", store.Deref(ts.a.Store.PasteFileFor(exp).StoragePath))
	ts.a.DB.Exec("UPDATE `pastefy_pastes` SET `expire_at` = ? WHERE `key` = ?", time.Now().Add(-time.Minute), exp)
	ts.a.Store.DeleteExpiredPastes()
	_, err = os.Stat(expPath)
	expect(t, "expired file paste and its file removed", sp(os.IsNotExist(err), ts.do("GET", "/api/v2/paste/"+exp, "", nil).status), "true 404")

	off := newTestServer(t, "PASTEFY_UPLOAD_MAX_SIZE=0")
	r = off.upload("", nil, formFile{"file", "a", "", []byte("x")})
	expect(t, "uploads off -> 403", sp(r.status, r.json(t)["message"]), "403 File uploads are turned off on this server")
}

func TestE2EFormData(t *testing.T) {
	ts := newTestServer(t)
	body, ct := multipartBody(nil, formFile{"f", "hostname", "", []byte("my host\n")})
	r := ts.do("POST", "/", "", body, "Content-Type", ct, "Host", "paste.example")
	m := regexp.MustCompile(`^https://paste\.example/([A-Za-z0-9]{8})\n$`).FindStringSubmatch(string(r.body))
	if m == nil {
		t.Fatalf("curl paste: %d %q", r.status, r.body)
	}
	p := ts.a.Store.PasteByKey(m[1])
	expect(t, "curl paste", sp(p.GetVisibility(), store.Deref(p.Title), store.Deref(p.Content), store.Deref(p.Type)), "PUBLIC f my host\n PASTE")

	body, ct = multipartBody(nil, formFile{"f", "a", "", []byte("1")}, formFile{"g", "b", "", []byte("2")}, formFile{"zz", "c", "", []byte("3")}, formFile{"Abc", "d", "", []byte("4")})
	r = ts.do("POST", "/", "", body, "Content-Type", ct)
	p = ts.a.Store.PasteByKey(strings.TrimSpace(string(r.body))[len(strings.TrimSpace(string(r.body)))-8:])
	expect(t, "multi-paste in the Java server's order", sp(store.Deref(p.Type), store.Deref(p.Content), p.Title == nil),
		`MULTI_PASTE [{"name":"zz","contents":"3"},{"name":"Abc","contents":"4"},{"name":"f","contents":"1"},{"name":"g","contents":"2"}] true`)

	body, ct = multipartBody(nil, formFile{"rec", "rec.cast", "", []byte(`{"version": 2}`)})
	r = ts.do("POST", "/api/asciicasts", "", body, "Content-Type", ct, "Host", "paste.example")
	j := r.json(t)
	key := strings.TrimPrefix(j["url"].(string), "paste.example/")
	expect(t, "asciicast message", j["message"], "Created paste on https://paste.example/"+key)
	p = ts.a.Store.PasteByKey(key)
	expect(t, "asciicast paste", sp(store.Deref(p.Title), ts.a.Store.Tags(p)), "rec.cast [asciicast asciinema]")

	r = ts.do("POST", "/", "", []byte("--xyz--\r\n"), "Content-Type", "multipart/form-data; boundary=xyz")
	expect(t, "no file", string(r.body), "No file given. curl -F 'f=@filename' pastefy.app\n")
	expect(t, "not multipart", string(ts.do("POST", "/", "", []byte("a=b"), "Content-Type", "application/x-www-form-urlencoded").body), "No file given. curl -F 'f=@filename' pastefy.app\n")
}

func TestE2EPublicLists(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	pub := ts.create(u, map[string]any{"content": "public", "tags": []string{"go"}})
	ts.create(u, map[string]any{"content": "unlisted", "visibility": "UNLISTED"})
	enc := ts.create(u, map[string]any{"content": "enc", "encrypted": true})
	old := ts.create(u, map[string]any{"content": "old"})
	ts.a.DB.Exec("UPDATE `pastefy_pastes` SET `created_at` = ? WHERE `key` = ?", time.Now().Add(-10*24*time.Hour), old)
	for _, k := range []string{pub, enc, old} {
		ts.do("GET", "/api/v2/paste/"+k, "", nil) // views add engagement
	}
	time.Sleep(200 * time.Millisecond)
	keys := func(path string) []string {
		var out []string
		for _, x := range ts.do("GET", path, u, nil).list(t) {
			out = append(out, x["id"].(string))
		}
		return out
	}
	expect(t, "public list", len(keys("/api/v2/public-pastes")), 3)
	latest := keys("/api/v2/public-pastes/latest")
	expect(t, "latest: public only, newest first", sp(len(latest), latest[len(latest)-1] == old), "3 true")
	expect(t, "trending skips encrypted", len(keys("/api/v2/public-pastes/trending")), 2)
	expect(t, "trending window", keys("/api/v2/public-pastes/trending?trending=true"), []string{pub})
	expect(t, "filter_tags", keys("/api/v2/public-pastes/latest?filter_tags=go"), []string{pub})

	off := newTestServer(t, "PASTEFY_PUBLIC_PASTES=false")
	expect(t, "public lists off", off.do("GET", "/api/v2/public-pastes/latest", "", nil).status, 403)
}

func TestE2EThumbnailAndMeta(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	pid := ts.create(u, map[string]any{"title": "hello.go", "content": "package main\n\nfunc main() {}\n", "tags": []string{"go", "a b"}})
	priv := ts.create(u, map[string]any{"title": "p", "content": "x", "visibility": "PRIVATE"})
	unl := ts.create(u, map[string]any{"title": "u", "content": "x", "visibility": "UNLISTED"})
	enc := ts.create(u, map[string]any{"content": "x", "encrypted": true})

	r := ts.do("GET", "/"+pid+"/thumbnail.png", "", nil)
	img, err := png.Decode(bytes.NewReader(r.body))
	if err != nil {
		t.Fatalf("thumbnail isn't a PNG: %v (%d %s)", err, r.status, r.header.Get("Content-Type"))
	}
	expect(t, "thumbnail", sp(r.header.Get("Content-Type"), img.Bounds().Dx(), "x", img.Bounds().Dy()), "image/png 1027 x 471")
	r = ts.do("GET", "/"+priv+"/thumbnail.png", "", nil)
	expect(t, "private paste has no thumbnail (web app answers)", strings.HasPrefix(r.header.Get("Content-Type"), "text/html"), true)
	// Rendering the first image can take over 5 s under -race with coverage, which ends the limiter's window. Quick
	// requests after it make the limit hold either way: three are allowed per window, so the fourth is refused.
	ts.do("GET", "/"+enc+"/thumbnail.png", "", nil)
	ts.do("GET", "/"+priv+"/thumbnail.png", "", nil)
	expect(t, "fourth thumbnail in 5 s is rate limited", ts.do("GET", "/"+pid+"/thumbnail.png", "", nil).status, 429)

	// Meta tags off: paste pages are the plain web app
	r = ts.do("GET", "/"+pid, "", nil)
	expect(t, "meta off: plain index.html", string(r.body), testIndexHTML)

	on := newTestServer(t, "PASTEFY_META_TAGS=true", "PASTEFY_META_TAGS_PREVIEW_LENGTH=5")
	u = on.user("alice", store.UserTypeUser)
	pid = on.create(u, map[string]any{"title": "  hello \n world.go ", "content": "<package main>", "tags": []string{"go", "a b"}})
	unl = on.create(u, map[string]any{"title": "u", "content": "x", "visibility": "UNLISTED"})
	priv = on.create(u, map[string]any{"title": "p", "content": "x", "visibility": "PRIVATE"})
	enc = on.create(u, map[string]any{"content": "x", "encrypted": true})
	untitled := on.create("", map[string]any{"content": "x"})
	r = on.do("GET", "/"+pid, "", nil)
	html := string(r.body)
	base := "http://pastefy.test"
	for _, want := range []string{
		"<title>hello world.go</title>",
		`<meta name="description" content="View &quot;hello world.go&quot; by @alice on Pastefy." />`,
		`<meta name="author" content="Name of alice (@alice)" />`,
		`<link rel="canonical" href="` + base + "/" + pid + `" />`,
		`<meta property="og:site_name" content="Pastefy" /><meta property="og:type" content="article" />`,
		`<meta property="og:image" content="` + base + "/" + pid + `/thumbnail.png" />`,
		`<meta property="article:author" content="` + base + `/@alice" />`,
		`<meta name="twitter:card" content="summary_large_image" />`,
		`<meta name="twitter:creator" content="@alice" />`,
		`<div id="app"><main id="seo-content"><h1 title="paste-title">hello world.go</h1>`,
		`<pre><code>&lt;pack</code></pre>`,
		`<h2>Tags</h2><a href="` + base + `/tags/go" class="seo-tag">go</a> <a href="` + base + `/tags/a%20b" class="seo-tag">a b</a> </main></div>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("paste page lacks %s\n%s", want, html)
		}
	}
	expect(t, "paste page content type", r.header.Get("Content-Type"), "text/html; charset=UTF-8")
	expect(t, "the original meta tags are replaced", strings.Contains(html, `content="Pastefy">`), false)
	html = string(on.do("GET", "/"+unl, "", nil).body)
	expect(t, "unlisted: meta tags but no content or author", sp(strings.Contains(html, `<meta name="description" content="View &quot;u&quot; on Pastefy." />`), strings.Contains(html, "seo-content"), strings.Contains(html, "author")), "true false false")
	expect(t, "untitled paste", strings.Contains(string(on.do("GET", "/"+untitled, "", nil).body), `<title>Paste</title>`), true)
	for name, path := range map[string]string{"private": "/" + priv, "encrypted": "/" + enc, "unknown 8-character path": "/settings", "not a paste id": "/explore"} {
		r = on.do("GET", path, "", nil)
		expect(t, name+": plain web app", sp(r.status, string(r.body) == testIndexHTML), "200 true")
	}
	expect(t, "static files still served", string(on.do("GET", "/favicon.ico", "", nil).body), "icon")

	r = on.do("GET", "/tags/a%20b", "", nil)
	html = string(r.body)
	for _, want := range []string{
		"<title>a b | Pastefy</title>",
		`<meta name="description" content="Explore public pastes tagged &quot;a b&quot; on Pastefy." />`,
		`<link rel="canonical" href="` + base + `/tags/a%20b" />`,
		`<main id="seo-content"><h1>a b</h1><p>Explore public pastes tagged &quot;a b&quot; on Pastefy.</p><p>Public pastes: 1</p></main>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("tag page lacks %s\n%s", want, html)
		}
	}
	expect(t, "unknown tag page creates the tag listing", sp(on.do("GET", "/tags/newtag", "", nil).status, on.a.Store.TagByName("newtag") != nil), "200 true")
}

type fakeAI struct {
	mu       sync.Mutex
	analyzed []string
}

func (f *fakeAI) GenerateTags(p *store.Paste) (app.AITags, error) {
	return app.AITags{Tags: []string{"go", "java", "a", "b", "c", "d", "e"}, FileName: "main", FileExtension: "go"}, nil
}

func (f *fakeAI) EnqueueAnalysis(p *store.Paste) {
	f.mu.Lock()
	f.analyzed = append(f.analyzed, p.Key)
	f.mu.Unlock()
}

type fakeAnalytics struct {
	mu     sync.Mutex
	visits []string
}

func (f *fakeAnalytics) Track(c *httpx.Ctx, p *store.Paste, visitor *store.User, visitType string) {
	f.mu.Lock()
	f.visits = append(f.visits, p.Key+" "+visitType)
	f.mu.Unlock()
}

func TestE2EAIAndAnalytics(t *testing.T) {
	ts := newTestServer(t)
	ai, an := &fakeAI{}, &fakeAnalytics{}
	ts.a.AI, ts.a.Analytics = ai, an
	admin := ts.user("root", store.UserTypeAdmin)

	pid := ts.create("", map[string]any{"title": "", "content": "package main", "tags": []string{"go"}, "ai": true})
	var p map[string]any
	for i := 0; i < 50; i++ {
		p = pasteOf(t, ts.do("GET", "/api/v2/paste/"+pid, "", nil))
		if p["title"] == "main.go" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	expect(t, "AI tags: the asked-for tag plus five more, title from the suggestion", sp(p["tags"], p["title"]), "[go java a b c d] main.go")
	enc := ts.create("", map[string]any{"title": "", "content": "x", "encrypted": true, "ai": true})
	time.Sleep(100 * time.Millisecond)
	expect(t, "no AI for encrypted pastes", sp(pasteOf(t, ts.do("GET", "/api/v2/paste/"+enc, "", nil))["tags"]), "[]")

	expect(t, "AI analysis queued", ts.do("POST", "/api/v2/paste/"+pid+"/ai-analysis", admin, nil).status, 200)
	expect(t, "queued paste", ai.analyzed, []string{pid})

	an.visits = nil
	ts.do("GET", "/api/v2/paste/"+pid, "", nil)
	ts.do("GET", "/api/v2/paste/"+pid+"?from_frontend=true", "", nil)
	ts.do("GET", "/"+pid+"/raw", "", nil)
	expect(t, "visits tracked", an.visits, []string{pid + " PAGE", pid + " RAW"})
}

// TestE2ELoginRequiredHidesListsAndPreviews checks that with PASTEFY_LOGIN_REQUIRED=true, signed-out visitors (and
// blocked or waiting accounts) get no paste lists and no link previews, while signed-in users still do.
func TestE2ELoginRequiredHidesListsAndPreviews(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_LOGIN_REQUIRED=true", "PASTEFY_META_TAGS=true")
	u := ts.user("alice", store.UserTypeUser)
	blocked := ts.user("mallory", store.UserTypeBlocked)
	waiting := ts.user("wendy", store.UserTypeAwaitingAccess)
	pid := ts.create(u, map[string]any{"title": "secret plan", "content": "PUBLIC-BODY", "tags": []string{"go"}})

	lists := []string{"/api/v2/paste", "/api/v2/public-pastes", "/api/v2/public-pastes/trending", "/api/v2/public-pastes/latest"}
	for _, path := range lists {
		for _, who := range []string{"", blocked, waiting} {
			r := ts.do("GET", path, who, nil)
			expect(t, "list "+path+" for "+sp(who), r.status, 401)
			expect(t, "no content in "+path, strings.Contains(string(r.body), "PUBLIC-BODY"), false)
		}
		expect(t, "signed-in list "+path, ts.do("GET", path, u, nil).status, 200)
	}
	for _, path := range []string{"/" + pid, "/tags/go"} {
		r := ts.do("GET", path, "", nil)
		expect(t, "signed-out preview "+path+" is the plain web app", string(r.body), testIndexHTML)
	}
	signedIn := string(ts.do("GET", "/"+pid, u, nil).body)
	expect(t, "signed-in preview has the title", strings.Contains(signedIn, "<title>secret plan</title>"), true)

	// With public pastes off, the lists answer that the feature is off before asking for a sign-in, as in Java
	off := newTestServer(t, "PASTEFY_LOGIN_REQUIRED=true", "PASTEFY_PUBLIC_PASTES=false")
	r := off.do("GET", "/api/v2/public-pastes", "", nil)
	expect(t, "public pastes off", r.status, 403)
	expect(t, "public pastes off answer", strings.Contains(string(r.body), "FeatureDisabledException"), true)

	// Without PASTEFY_LOGIN_REQUIRED the lists and previews stay public
	open := newTestServer(t, "PASTEFY_META_TAGS=true")
	ou := open.user("alice", store.UserTypeUser)
	op := open.create(ou, map[string]any{"title": "plan", "content": "x"})
	for _, path := range lists {
		expect(t, "open list "+path, open.do("GET", path, "", nil).status, 200)
	}
	expect(t, "open preview", strings.Contains(string(open.do("GET", "/"+op, "", nil).body), "<title>plan</title>"), true)
}

// TestE2ETagPageListsOnlyThatTag checks the two lists a tag page shows (trending and latest) without
// Elasticsearch, with the web app's own parameters: only pastes with that tag come back.
func TestE2ETagPageListsOnlyThatTag(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	shell := ts.create(u, map[string]any{"title": "s", "content": "x", "visibility": "PUBLIC", "tags": []string{"lang-shell"}})
	ts.create(u, map[string]any{"title": "o", "content": "y", "visibility": "PUBLIC", "tags": []string{"other"}})
	ts.create(u, map[string]any{"title": "n", "content": "z", "visibility": "PUBLIC"})
	keys := func(path string) []string {
		var list []map[string]any
		r := ts.do("GET", path, "", nil)
		if err := json.Unmarshal(r.body, &list); err != nil {
			t.Fatalf("%s: %s", path, r.body)
		}
		out := []string{}
		for _, p := range list {
			out = append(out, p["id"].(string))
		}
		return out
	}
	expect(t, "trending on the tag page", keys("/api/v2/public-pastes/trending?filter_tags=lang-shell&shorten_content=true&trending=true"), []string{shell})
	expect(t, "latest on the tag page", keys("/api/v2/public-pastes/latest?filter_tags=lang-shell"), []string{shell})
}
