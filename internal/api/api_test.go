package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// testServer is an app on a fresh SQLite database with this package's routes, and some users and keys.
type testServer struct {
	t    *testing.T
	a    *app.App
	srv  *httptest.Server
	keys map[string]string
}

func newTestServer(t *testing.T, env ...string) *testServer {
	t.Helper()
	return newTestServerWith(t, nil, env...)
}

// newTestServerWith is newTestServer with more routes registered (after this package's) before the server starts.
func newTestServerWith(t *testing.T, more func(*app.App), env ...string) *testServer {
	t.Helper()
	dir := t.TempDir()
	environ := append([]string{
		"DATABASE_DRIVER=sqlite",
		"DATABASE_FILE=" + filepath.Join(dir, "test.sqlite"),
		"PASTEFY_UPLOAD_DIR=" + filepath.Join(dir, "uploads"),
		"SERVER_NAME=http://localhost:1",
	}, env...)
	cfg := config.Load("", environ, nil)
	a, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.DB.Close() })
	if err := a.Migrate(true); err != nil {
		t.Fatal(err)
	}
	a.SetupMiddleware()
	Register(a)
	if more != nil {
		more(a)
	}
	ts := &testServer{t: t, a: a, srv: httptest.NewServer(a.Router), keys: map[string]string{}}
	t.Cleanup(ts.srv.Close)

	for _, u := range []struct{ id, name, typ string }{
		{"alice001", "alice", store.UserTypeUser}, {"bob00001", "bob", store.UserTypeUser},
		{"admin001", "admin", store.UserTypeAdmin}, {"blocked1", "blocked", store.UserTypeBlocked},
		{"await001", "await", store.UserTypeAwaitingAccess},
	} {
		user := &store.User{ID: u.id, Name: store.Ptr(strings.ToUpper(u.name)), UniqueName: store.Ptr(u.name),
			Email: store.Ptr(u.name + "@example.com"), AuthID: store.Ptr(u.name), AuthProvider: store.Ptr("LOCAL"),
			Type: store.Ptr(u.typ), PasswordHash: store.Ptr("$argon2id$secret-hash")}
		if err := a.Store.SaveUser(user); err != nil {
			t.Fatal(err)
		}
		ts.addKey(u.name, u.id, store.AuthKeyUser, "")
	}
	ts.addKey("alice-api", "alice001", store.AuthKeyAPI, "")
	ts.addKey("alice-none", "alice001", store.AuthKeyAccessToken, "[]")
	ts.addKey("alice-folders", "alice001", store.AuthKeyAccessToken, `["folders:read"]`)
	ts.addKey("admin-read", "admin001", store.AuthKeyAccessToken, `["admin.users:read"]`)
	return ts
}

func (ts *testServer) addKey(name, userID, typ, scopes string) {
	k := store.NewAuthKey(userID, typ)
	if typ == store.AuthKeyUser {
		k.Remember = store.Ptr(true)
		k.ExpiresAt = store.Ptr(time.Now().Add(time.Hour))
		k.LastUsedAt = store.Ptr(store.Now())
	}
	if scopes != "" {
		k.Scopes = &scopes
	}
	if err := ts.a.Store.SaveAuthKey(k); err != nil {
		ts.t.Fatal(err)
	}
	ts.keys[name] = *k.Key
}

// do sends a request as the named key ("" for signed out) and returns the status, headers and decoded JSON body.
func (ts *testServer) do(method, path, key, body string) (int, http.Header, any) {
	ts.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, ts.srv.URL+path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+ts.keys[key])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		ts.t.Fatalf("%s %s: body isn't JSON: %s", method, path, raw)
	}
	return res.StatusCode, res.Header, v
}

func (ts *testServer) expectStatus(method, path, key, body string, want int) any {
	ts.t.Helper()
	status, _, v := ts.do(method, path, key, body)
	if status != want {
		ts.t.Errorf("%s %s as %q: status %d, want %d (%v)", method, path, key, status, want, v)
	}
	return v
}

func field(v any, name string) any {
	if m, ok := v.(map[string]any); ok {
		return m[name]
	}
	return nil
}

func TestSettingsTimeZone(t *testing.T) {
	ts := newTestServer(t)
	if tz := field(ts.expectStatus("GET", "/api/v2/user", "alice", "", 200), "time_zone"); tz != nil {
		t.Errorf("time zone starts as %v, want unset", tz)
	}
	v := ts.expectStatus("PUT", "/api/v2/user/settings", "alice", `{"time_zone":"America/Los_Angeles"}`, 200)
	if field(v, "time_zone") != "America/Los_Angeles" {
		t.Errorf("saved zone = %v", field(v, "time_zone"))
	}
	v = ts.expectStatus("PUT", "/api/v2/user/settings", "alice", `{"time_zone":"Mars/Olympus"}`, 400)
	if field(v, "exception") != "HTTPException" {
		t.Errorf("unknown zone: %v", v)
	}
	if field(ts.expectStatus("GET", "/api/v2/user", "alice", "", 200), "time_zone") != "America/Los_Angeles" {
		t.Error("zone not kept after a bad request")
	}
	ts.expectStatus("PUT", "/api/v2/user/settings", "", `{"time_zone":"UTC"}`, 401)
	ts.expectStatus("PUT", "/api/v2/user/settings", "alice-api", `{"time_zone":"UTC"}`, 403)
	ts.expectStatus("PUT", "/api/v2/user/settings", "alice-none", `{"time_zone":"UTC"}`, 403)
	ts.expectStatus("PUT", "/api/v2/user/settings", "blocked", `{"time_zone":"UTC"}`, 401)
	ts.expectStatus("PUT", "/api/v2/user/settings", "await", `{"time_zone":"UTC"}`, 403)
	if tz := field(ts.expectStatus("PUT", "/api/v2/user/settings", "alice", `{"time_zone":" "}`, 200), "time_zone"); tz != nil {
		t.Errorf("blank zone should clear, got %v", tz)
	}
	ts.expectStatus("PUT", "/api/v2/user/settings", "alice", `{"time_zone":" Asia/Kolkata "}`, 200)
	if u := ts.a.Store.UserByID("alice001"); store.Deref(u.TimeZone) != "Asia/Kolkata" {
		t.Errorf("stored zone = %v", store.Deref(u.TimeZone))
	}
	ts.expectStatus("PUT", "/api/v2/user/settings", "alice", `{"time_zone":"EST"}`, 400)
}

func TestFoldersAndOverview(t *testing.T) {
	ts := newTestServer(t)
	top := field(ts.expectStatus("POST", "/api/v2/folder", "alice", `{"name":"top"}`, 200), "folder")
	if field(top, "children") == nil || field(top, "pastes") == nil {
		t.Errorf("a new folder lists empty children and pastes: %v", top)
	}
	topID := field(top, "id").(string)
	child := field(ts.expectStatus("POST", "/api/v2/folder", "alice", `{"name":"child","parent":"`+topID+`"}`, 200), "folder")
	childID := field(child, "id").(string)
	// bob can't put a folder inside alice's
	bobs := field(ts.expectStatus("POST", "/api/v2/folder", "bob", `{"name":"x","parent":"`+topID+`"}`, 200), "folder")
	if f := ts.a.Store.FolderByKey(field(bobs, "id").(string)); f.Parent != nil {
		t.Error("parent of another user was used")
	}
	ts.expectStatus("POST", "/api/v2/folder", "alice", `{}`, 400)
	ts.expectStatus("POST", "/api/v2/folder", "", `{"name":"x"}`, 401)
	ts.expectStatus("POST", "/api/v2/folder", "alice-none", `{"name":"x"}`, 403)

	p := store.NewPaste()
	p.UserID = store.Ptr("alice001")
	p.Folder = &childID
	p.Visibility = store.Ptr(store.VisibilityPrivate)
	p.SetContent("secret")
	if err := ts.a.Store.SavePaste(p); err != nil {
		t.Fatal(err)
	}

	// The owner sees the private paste in the folder, others don't
	owner := ts.expectStatus("GET", "/api/v2/folder/"+childID, "alice", "", 200)
	if n := len(field(owner, "pastes").([]any)); n != 1 {
		t.Errorf("owner sees %d pastes, want 1", n)
	}
	if tags := field(field(owner, "pastes").([]any)[0], "tags"); tags == nil {
		t.Error("an existing paste always has tags ([])")
	}
	other := ts.expectStatus("GET", "/api/v2/folder/"+childID, "bob", "", 200)
	if n := len(field(other, "pastes").([]any)); n != 0 {
		t.Errorf("another user sees %d pastes, want 0", n)
	}
	ts.expectStatus("GET", "/api/v2/folder/nope", "alice", "", 404)
	ts.expectStatus("GET", "/api/v2/folder/"+childID, "blocked", "", 401)

	// Lists: own folders only; admins see all; signed out refused
	status, h, list := ts.do("GET", "/api/v2/folder?page_limit=1", "alice", "")
	if status != 200 || len(list.([]any)) != 1 || h.Get("PAGINATION_LIMIT") != "1" || h.Get("PAGINATION_PAGE") != "0" {
		t.Errorf("folder list page: %d %v %v", status, h, list)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/folder", "alice", "", 200).([]any)); n != 2 {
		t.Errorf("alice lists %d folders, want 2", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/folder?filter[parent]=null", "alice", "", 200).([]any)); n != 1 {
		t.Errorf("filter parent=null gives %d folders, want 1", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/folder", "admin", "", 200).([]any)); n != 3 {
		t.Errorf("admin lists %d folders, want 3", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/folder?user_id=bob00001", "admin", "", 200).([]any)); n != 1 {
		t.Errorf("admin with user_id lists %d folders, want 1", n)
	}
	ts.expectStatus("GET", "/api/v2/folder", "", "", 403)
	ts.expectStatus("GET", "/api/v2/folder", "alice-folders", "", 200)

	ov := ts.expectStatus("GET", "/api/v2/user/overview", "alice", "", 200)
	if n := len(field(ov, "folder").([]any)); n != 1 {
		t.Errorf("overview lists %d top-level folders, want 1", n)
	}
	ts.expectStatus("GET", "/api/v2/user/overview", "alice-folders", "", 403)
	tree := ts.expectStatus("GET", "/api/v2/user/folders?hide_children", "alice", "", 200).([]any)
	if len(tree) != 1 || field(tree[0], "children") != nil {
		t.Errorf("tree with hide_children: %v", tree)
	}

	// Deleting: others get success false; the owner removes the folder, its sub-folder and every paste in them
	if field(ts.expectStatus("DELETE", "/api/v2/folder/"+topID, "bob", "", 200), "success") != false {
		t.Error("another user deleted the folder")
	}
	if field(ts.expectStatus("DELETE", "/api/v2/folder/"+topID, "alice", "", 200), "success") != true {
		t.Error("owner couldn't delete the folder")
	}
	if ts.a.Store.FolderByKey(childID) != nil || ts.a.Store.PasteByKey(p.Key) != nil {
		t.Error("sub-folder or private paste left behind")
	}
}

func TestAdminUsers(t *testing.T) {
	ts := newTestServer(t)
	ts.expectStatus("GET", "/api/v2/admin/users", "", "", 401)
	ts.expectStatus("GET", "/api/v2/admin/users", "alice", "", 403)
	status, h, v := ts.do("GET", "/api/v2/admin/users", "admin", "")
	if status != 200 || len(v.([]any)) != 5 || h.Get("PAGINATION_LIMIT") != "10" {
		t.Fatalf("admin list: %d %v", status, v)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "password") || strings.Contains(string(raw), "argon2") {
		t.Error("the admin API shows password hashes")
	}
	first := v.([]any)[0]
	for _, f := range []string{"id", "unique_name", "e_mail", "auth_provider", "type", "created_at", "updated_at"} {
		if field(first, f) == nil {
			t.Errorf("admin user lacks %s: %v", f, first)
		}
	}
	if _, err := time.Parse("2006-01-02 15:04:05", field(first, "created_at").(string)); err != nil {
		t.Errorf("created_at format: %v", err)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/admin/users?filter[type]=BLOCKED", "admin", "", 200).([]any)); n != 1 {
		t.Errorf("filter type=BLOCKED gives %d", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/admin/users?filter[e_mail]=bob@example.com", "admin", "", 200).([]any)); n != 1 {
		t.Errorf("filter e_mail gives %d", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/admin/users?search=BLOCK", "admin", "", 200).([]any)); n != 1 {
		t.Errorf("search gives %d", n)
	}
	ts.expectStatus("GET", "/api/v2/admin/users", "admin-read", "", 200)
	ts.expectStatus("GET", "/api/v2/admin/users/bob00001", "admin", "", 200)
	ts.expectStatus("GET", "/api/v2/admin/users/nobody01", "admin", "", 404)

	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin-read", `{"name":"Nope"}`, 403)
	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin", `{"name":"x"}`, 400)
	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin", `{"type":"ROOT"}`, 400)
	ts.expectStatus("PUT", "/api/v2/admin/users/nobody01", "admin", `{"name":"Nobody"}`, 404)
	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin", `{"name":"Robert","type":"BLOCKED"}`, 200)
	if u := ts.a.Store.UserByID("bob00001"); store.Deref(u.Name) != "Robert" || u.UserType() != store.UserTypeBlocked {
		t.Errorf("edit not saved: %+v", u)
	}
	ts.expectStatus("GET", "/api/v2/user/overview", "bob", "", 401) // blocked now

	ts.expectStatus("DELETE", "/api/v2/admin/users/bob00001", "admin-read", "", 403)
	ts.expectStatus("DELETE", "/api/v2/admin/users/nobody01", "admin", "", 404)
	ts.expectStatus("DELETE", "/api/v2/admin/users/bob00001", "admin", "", 200)
	if ts.a.Store.UserByID("bob00001") != nil || ts.a.Store.AuthKeyByKey(ts.keys["bob"]) != nil {
		t.Error("user or their key left behind")
	}
}

func TestNotificationsKeysTagsStats(t *testing.T) {
	ts := newTestServer(t)
	ts.a.Store.SendNotification("alice001", "hello", "/x")
	ts.a.Store.SendNotification("alice001", "second", "")
	list := ts.expectStatus("GET", "/api/v2/user/notification?not_received", "alice", "", 200).([]any)
	if len(list) != 2 || field(list[0], "received") != false {
		t.Fatalf("notifications: %v", list)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/user/notification?not_received", "alice", "", 200).([]any)); n != 0 {
		t.Errorf("listed notifications should now be received, %d left", n)
	}
	ts.expectStatus("GET", "/api/v2/user/notification/readall", "alice", "", 200)
	if n := len(ts.expectStatus("GET", "/api/v2/user/notification?not_read", "alice", "", 200).([]any)); n != 0 {
		t.Errorf("%d unread after readall", n)
	}
	if field(ts.expectStatus("POST", "/api/v2/user/notification", "alice", "", 200), "success") != false {
		t.Error("adding a notification is not implemented and answers success false")
	}
	ts.expectStatus("GET", "/api/v2/user/notification", "alice-none", "", 403)

	k := ts.expectStatus("POST", "/api/v2/user/keys", "alice", "", 200)
	key, _ := field(k, "key").(string)
	if len(key) != 60 {
		t.Fatalf("new key: %v", k)
	}
	keys := ts.expectStatus("GET", "/api/v2/user/keys", "alice", "", 200).([]any)
	if len(keys) != 2 { // the fixture's API key and the new one
		t.Errorf("keys: %v", keys)
	}
	ts.expectStatus("POST", "/api/v2/user/keys", "alice-none", "", 403)
	ts.expectStatus("DELETE", "/api/v2/user/keys/"+key, "bob", "", 200)
	if ts.a.Store.AuthKeyByKey(key) == nil {
		t.Error("another user deleted the key")
	}
	ts.expectStatus("DELETE", "/api/v2/user/keys/"+key, "alice", "", 200)
	if ts.a.Store.AuthKeyByKey(key) != nil {
		t.Error("key not deleted")
	}

	tag := ts.expectStatus("GET", "/api/v2/public/tags/newtag", "", "", 200)
	if field(tag, "tag") != "newtag" || field(tag, "paste_count") != float64(0) {
		t.Errorf("tag: %v", tag)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/public/tags?filter[tag]=newtag", "", "", 200).([]any)); n != 1 {
		t.Errorf("new tag not listed")
	}
	ts.expectStatus("GET", "/api/v2/public/user/alice", "", "", 200)
	ts.expectStatus("GET", "/api/v2/public/user/nobody", "", "", 404)

	ts.expectStatus("GET", "/api/v2/app/stats", "", "", 403)
	ts.expectStatus("GET", "/api/v2/app/stats", "alice-none", "", 403)
	stats := ts.expectStatus("GET", "/api/v2/app/stats", "alice", "", 200)
	if field(stats, "user_count") != float64(5) || field(stats, "s3pastes") != float64(0) || field(stats, "tag_count") != float64(1) {
		t.Errorf("stats: %v", stats)
	}
}

func TestConfigFlags(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_PUBLIC_STATS=true", "PASTEFY_LIST_PASTES=true", "PASTEFY_PUBLIC_PASTES=false",
		"PASTEFY_INFO_CUSTOM_NAME=Mine", "PASTEFY_INFO_CUSTOM_FOOTER=Imprint=https://a.example", "PASTEFY_UPLOAD_MAX_SIZE=0")
	ts.expectStatus("GET", "/api/v2/app/stats", "", "", 200)
	ts.expectStatus("GET", "/api/v2/folder", "", "", 200)
	ts.expectStatus("GET", "/api/v2/public/tags", "", "", 403)
	ts.expectStatus("GET", "/api/v2/public/user/alice", "", "", 403)
	info := ts.expectStatus("GET", "/api/v2/app/info", "", "", 200)
	if field(info, "custom_name") != "Mine" || field(info, "custom_logo") != nil || field(info, "file_upload_max_size") != float64(0) ||
		field(field(info, "custom_footer"), "Imprint") != "https://a.example" || field(info, "public_pastes_enabled") != false {
		t.Errorf("app info: %v", info)
	}
}
