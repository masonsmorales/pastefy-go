package api

import (
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// savePaste stores a paste with a distinct creation time (minutes after a fixed base) so list order is stable.
func (ts *testServer) savePaste(key, owner, visibility string, minute int) *store.Paste {
	ts.t.Helper()
	p := store.NewPaste()
	p.Key = key
	p.Title = store.Ptr("title " + key)
	p.SetContent("content of " + key)
	p.Visibility = store.Ptr(visibility)
	if owner != "" {
		p.UserID = store.Ptr(owner)
	}
	created := time.Date(2026, 12, 30, 0, minute, 0, 0, time.UTC)
	p.CreatedAt = &created
	if err := ts.a.Store.SavePaste(p); err != nil {
		ts.t.Fatal(err)
	}
	return p
}

func (ts *testServer) star(userID, key string) {
	ts.t.Helper()
	if err := ts.a.DB.Insert("paste_stars", &store.PasteStar{Paste: store.Ptr(key), UserID: store.Ptr(userID)}); err != nil {
		ts.t.Fatal(err)
	}
}

func ids(t *testing.T, v any) []string {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %v", v)
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		id, _ := field(p, "id").(string)
		out = append(out, id)
	}
	return out
}

func q(s string) string { return url.QueryEscape(s) }

func TestPageParam(t *testing.T) {
	cases := []struct {
		query   string
		want    int
		wantErr bool
	}{
		{"", 0, false},
		{"page=1", 0, false},
		{"page=3", 2, false},
		{"page=" + q(" 2 "), 1, false},
		{"page=", 0, false}, // blank is the first page, as in the Java server
		{"page=0", 0, true},
		{"page=-4", 0, true},
		{"page=abc", 0, true},
		{"page=1.5", 0, true},
		{"page=99999999999", 0, true},
	}
	for _, c := range cases {
		ctx := &httpx.Ctx{W: httptest.NewRecorder(), R: httptest.NewRequest("GET", "/x?"+c.query, nil)}
		got, err := pageParam(ctx)
		if c.wantErr {
			he, ok := err.(*httpx.Error)
			if !ok || he.Status != 400 || he.Name != "HTTPException" || he.Message != "'page' must be a whole number of at least 1" {
				t.Errorf("%q: got %d, %v; want a 400 HTTPException", c.query, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: got %d, %v; want %d", c.query, got, err, c.want)
		}
	}
}

// The routes of the signed-in user's lists share the same middleware and scopes.
func TestUserListAccess(t *testing.T) {
	ts := newTestServer(t)
	ts.addKey("alice-pastes", "alice001", store.AuthKeyAccessToken, `["pastes:read"]`)
	ts.addKey("alice-stars", "alice001", store.AuthKeyAccessToken, `["stars"]`)
	ts.addKey("alice-shared", "alice001", store.AuthKeyAccessToken, `["sharedpastes:read"]`)
	cases := []struct {
		path, key string
		want      int
	}{
		{"/api/v2/user/pastes", "", 401},
		{"/api/v2/user/pastes", "blocked", 401},
		{"/api/v2/user/pastes", "await", 403},
		{"/api/v2/user/pastes", "alice-none", 403},
		{"/api/v2/user/pastes", "alice-stars", 403},
		{"/api/v2/user/pastes", "alice-pastes", 200},
		{"/api/v2/user/pastes", "alice-api", 200},
		{"/api/v2/user/pastes", "alice", 200},
		{"/api/v2/user/starred-pastes", "", 401},
		{"/api/v2/user/starred-pastes", "blocked", 401},
		{"/api/v2/user/starred-pastes", "await", 403},
		{"/api/v2/user/starred-pastes", "alice-pastes", 403},
		{"/api/v2/user/starred-pastes", "alice-stars", 200}, // a group scope covers stars:read
		{"/api/v2/user/starred-pastes", "alice", 200},
		{"/api/v2/user/sharedpastes", "", 401},
		{"/api/v2/user/sharedpastes", "blocked", 401},
		{"/api/v2/user/sharedpastes", "await", 403},
		{"/api/v2/user/sharedpastes", "alice-none", 403},
		{"/api/v2/user/sharedpastes", "alice-shared", 200},
		{"/api/v2/user/sharedpastes", "alice", 200},
		{"/api/v2/user/folders", "alice-pastes", 403},
		{"/api/v2/user/folders", "alice-folders", 200},
		{"/api/v2/user/overview", "alice-pastes", 403},
		{"/api/v2/user/overview?page=x", "alice", 400},
	}
	for _, c := range cases {
		ts.expectStatus("GET", c.path, c.key, "", c.want)
	}
}

func TestUserPastes(t *testing.T) {
	ts := newTestServer(t)
	ts.savePaste("apub0001", "alice001", store.VisibilityPublic, 1)
	ts.savePaste("aunl0001", "alice001", store.VisibilityUnlisted, 2)
	ts.savePaste("apriv001", "alice001", store.VisibilityPrivate, 3)
	ts.savePaste("bpub0001", "bob00001", store.VisibilityPublic, 4)
	ts.savePaste("anon0001", "", store.VisibilityPublic, 5)
	long := ts.savePaste("along001", "alice001", store.VisibilityPublic, 6)
	long.SetContent(strings.Repeat("y", 500))
	if err := ts.a.Store.SavePaste(long); err != nil {
		t.Fatal(err)
	}
	ts.star("alice001", "apub0001")
	ts.a.Store.AddTag(ts.a.Store.PasteByKey("apub0001"), "go")

	cases := []struct {
		name, query string
		want        []string
	}{
		{"own pastes only, private included, newest first", "", []string{"along001", "apriv001", "aunl0001", "apub0001"}},
		{"page_limit", "?page_limit=2", []string{"along001", "apriv001"}},
		{"second page", "?page_limit=2&page=2", []string{"aunl0001", "apub0001"}},
		{"page past the end", "?page_limit=2&page=9", []string{}},
		{"ascending sort", "?sort=" + q("+createdAt"), []string{"apub0001", "aunl0001", "apriv001", "along001"}},
		{"filter by visibility", "?filter[visibility]=PRIVATE", []string{"apriv001"}},
		{"a filter can't widen the list to other users", "?filter[userId]=bob00001", []string{}},
		{"neither can a JSON $or", "?filters=" + q(`{"$or":[{"userId":"bob00001"},{"visibility":"PUBLIC"}]}`), []string{"along001", "apub0001"}},
		{"filters userId is replaced", "?filters=" + q(`{"userId":"bob00001"}`), []string{"along001", "apriv001", "aunl0001", "apub0001"}},
		{"filter_tags", "?filter_tags=go", []string{"apub0001"}},
		{"search", "?search=aunl", []string{"aunl0001"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ids(t, ts.expectStatus("GET", "/api/v2/user/pastes"+c.query, "alice", "", 200))
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}

	// Each paste has its owner, its star and its tags ([] when none)
	list := ts.expectStatus("GET", "/api/v2/user/pastes", "alice", "", 200).([]any)
	for _, p := range list {
		if field(field(p, "user"), "id") != "alice001" || field(p, "tags") == nil || field(p, "starred") == nil {
			t.Errorf("paste without user, tags or starred: %v", p)
		}
		if field(p, "id") == "apub0001" && (field(p, "starred") != true || len(field(p, "tags").([]any)) != 1) {
			t.Errorf("apub0001: %v", p)
		}
		if field(p, "id") == "aunl0001" && (field(p, "starred") != false || len(field(p, "tags").([]any)) != 0) {
			t.Errorf("aunl0001: %v", p)
		}
	}
	short := ts.expectStatus("GET", "/api/v2/user/pastes?shorten_content=true&page_limit=1", "alice", "", 200).([]any)
	if c, _ := field(short[0], "content").(string); c != strings.Repeat("y", 300)+"..." {
		t.Errorf("shorten_content: %d characters", len(c))
	}

	// Bob sees his own only
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/pastes", "bob", "", 200)); strings.Join(got, ",") != "bpub0001" {
		t.Errorf("bob: %v", got)
	}
	// An admin's own list is still their own
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/pastes", "admin", "", 200)); len(got) != 0 {
		t.Errorf("admin: %v", got)
	}
	ts.expectStatus("GET", "/api/v2/user/pastes?page=x", "alice", "", 400)
	ts.expectStatus("GET", "/api/v2/user/pastes?page_limit=x", "alice", "", 400)
	ts.expectStatus("GET", "/api/v2/user/pastes?filter[nope]=1", "alice", "", 400)
	ts.expectStatus("GET", "/api/v2/user/pastes?filters="+q("{bad"), "alice", "", 400)
}

func TestStarredPastes(t *testing.T) {
	ts := newTestServer(t)
	ts.savePaste("bpub0001", "bob00001", store.VisibilityPublic, 1)
	ts.savePaste("bunl0001", "bob00001", store.VisibilityUnlisted, 2)
	ts.savePaste("bpub0002", "bob00001", store.VisibilityPublic, 3) // not starred
	ts.savePaste("apriv001", "alice001", store.VisibilityPrivate, 4)
	ts.savePaste("anon0001", "", store.VisibilityPublic, 5)
	for _, k := range []string{"bpub0001", "bunl0001", "apriv001", "anon0001"} {
		ts.star("alice001", k)
	}
	ts.star("bob00001", "bpub0002")

	got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes", "alice", "", 200))
	if strings.Join(got, ",") != "anon0001,apriv001,bunl0001,bpub0001" {
		t.Errorf("alice's stars: %v", got)
	}
	list := ts.expectStatus("GET", "/api/v2/user/starred-pastes", "alice", "", 200).([]any)
	for _, p := range list {
		if field(p, "starred") != true || field(p, "tags") == nil {
			t.Errorf("starred paste: %v", p)
		}
	}
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes?page_limit=1&page=2", "alice", "", 200)); strings.Join(got, ",") != "apriv001" {
		t.Errorf("second page: %v", got)
	}
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes", "bob", "", 200)); strings.Join(got, ",") != "bpub0002" {
		t.Errorf("bob's stars: %v", got)
	}
	// Admins aren't guarded, but the list is still only their own stars
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes", "admin", "", 200)); len(got) != 0 {
		t.Errorf("admin's stars: %v", got)
	}
	ts.expectStatus("GET", "/api/v2/user/starred-pastes?page=x", "alice", "", 400)
}

// A paste that its owner made private after someone starred it should drop out of that person's starred list,
// since they can no longer open it.
func TestStarredPasteMadePrivate(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	p := ts.savePaste("bpriv001", "bob00001", store.VisibilityPublic, 1)
	ts.star("alice001", "bpriv001")
	p.Visibility = store.Ptr(store.VisibilityPrivate)
	if err := ts.a.Store.SavePaste(p); err != nil {
		t.Fatal(err)
	}
	got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes", "alice", "", 200))
	if len(got) != 0 {
		t.Errorf("another user's private paste is listed in the starred list: %v", got)
	}
	for _, id := range ids(t, ts.expectStatus("GET", "/api/v2/paste", "alice", "", 200)) {
		if id == "bpriv001" {
			t.Errorf("another user's private paste is listed in the main paste list after being starred")
		}
	}
	// A starred paste that stays public or unlisted is still listed.
	ts.savePaste("bunl0001", "bob00001", store.VisibilityUnlisted, 1)
	ts.star("alice001", "bunl0001")
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/starred-pastes", "alice", "", 200)); len(got) != 1 || got[0] != "bunl0001" {
		t.Errorf("starred unlisted paste: got %v, want [bunl0001]", got)
	}
}

func TestSharedPastes(t *testing.T) {
	ts := newTestServer(t)
	ts.savePaste("bshare01", "bob00001", store.VisibilityUnlisted, 1)
	ts.savePaste("bshare02", "bob00001", store.VisibilityPublic, 2)
	share := func(target, key string, minute int) int {
		t.Helper()
		ts0 := time.Date(2026, 12, 30, 1, minute, 0, 0, time.UTC)
		s := &store.SharedPaste{UserID: store.Ptr("bob00001"), TargetID: store.Ptr(target), Paste: store.Ptr(key), CreatedAt: ts0, UpdatedAt: ts0}
		if err := ts.a.DB.Insert("shared_pastes", s); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	share("alice001", "bshare01", 1)
	share("alice001", "bshare02", 3)
	goneID := share("alice001", "gone0001", 2)
	share("admin001", "bshare02", 4)

	list := ts.expectStatus("GET", "/api/v2/user/sharedpastes", "alice", "", 200).([]any)
	if len(list) != 3 {
		t.Fatalf("shared list: %v", list)
	}
	// Newest share first; the share of a removed paste is shown as a missing paste
	if field(list[0], "id") != "bshare02" || field(list[2], "id") != "bshare01" {
		t.Errorf("order: %v", ids(t, list))
	}
	missing := list[1].(map[string]any)
	if missing["exists"] != false || len(missing) != 2 || missing["encrypted"] != false {
		t.Errorf("missing paste: %v", missing)
	}
	for _, i := range []int{0, 2} {
		if field(list[i], "tags") == nil || field(list[i], "user") != nil || field(list[i], "starred") != nil {
			t.Errorf("shared paste fields: %v", list[i])
		}
	}
	if n := ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_shared_pastes` WHERE `id` = ?", goneID); n != 0 {
		t.Error("the share of a removed paste was kept")
	}
	if n := len(ts.expectStatus("GET", "/api/v2/user/sharedpastes", "alice", "", 200).([]any)); n != 2 {
		t.Errorf("after cleanup: %d shares", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/user/sharedpastes?page=2", "alice", "", 200).([]any)); n != 0 {
		t.Errorf("page 2: %d shares", n)
	}
	if n := len(ts.expectStatus("GET", "/api/v2/user/sharedpastes", "bob", "", 200).([]any)); n != 0 {
		t.Errorf("bob sees %d shares he made, want 0", n)
	}
	if got := ids(t, ts.expectStatus("GET", "/api/v2/user/sharedpastes", "admin", "", 200)); strings.Join(got, ",") != "bshare02" {
		t.Errorf("admin: %v", got)
	}
	ts.expectStatus("GET", "/api/v2/user/sharedpastes?page=x", "alice", "", 400)
	short := ts.expectStatus("GET", "/api/v2/user/sharedpastes?shorten_content=true", "alice", "", 200).([]any)
	if field(short[0], "content") != "content of bshare02" {
		t.Errorf("short content unchanged: %v", short[0])
	}
}

func TestFolderPermissions(t *testing.T) {
	ts := newTestServer(t)
	ts.addKey("alice-fdel", "alice001", store.AuthKeyAccessToken, `["folders:delete"]`)
	ts.addKey("alice-fcreate", "alice001", store.AuthKeyAccessToken, `["folders:create"]`)
	mk := func(key, body string) string {
		t.Helper()
		v := ts.expectStatus("POST", "/api/v2/folder", key, body, 200)
		id, _ := field(field(v, "folder"), "id").(string)
		if id == "" {
			t.Fatalf("folder not created: %v", v)
		}
		return id
	}
	alices := mk("alice", `{"name":"alice's"}`)
	bobs := mk("bob", `{"name":"bob's"}`)

	// Creating: blocked and waiting accounts, and tokens without the scope, are refused
	ts.expectStatus("POST", "/api/v2/folder", "blocked", `{"name":"x"}`, 401)
	ts.expectStatus("POST", "/api/v2/folder", "await", `{"name":"x"}`, 403)
	ts.expectStatus("POST", "/api/v2/folder", "alice-fdel", `{"name":"x"}`, 403)
	viaToken := mk("alice-fcreate", `{"name":"by token"}`)
	if f := ts.a.Store.FolderByKey(viaToken); store.Deref(f.UserID) != "alice001" {
		t.Errorf("token folder owner %v", f.UserID)
	}
	// A parent that doesn't exist is ignored too
	if f := ts.a.Store.FolderByKey(mk("alice", `{"name":"orphan","parent":"nope0000"}`)); f.Parent != nil {
		t.Error("unknown parent used")
	}
	// Another user's folder can't be listed, read with private pastes, or deleted
	if got := ids(t, ts.expectStatus("GET", "/api/v2/folder", "bob", "", 200)); strings.Join(got, ",") != bobs {
		t.Errorf("bob lists %v", got)
	}
	ts.expectStatus("GET", "/api/v2/folder?user_id=alice001", "bob", "", 200) // user_id is for admins only...
	if got := ids(t, ts.expectStatus("GET", "/api/v2/folder?user_id=alice001", "bob", "", 200)); strings.Join(got, ",") != bobs {
		t.Errorf("...and ignored for others: %v", got)
	}
	ts.expectStatus("GET", "/api/v2/folder/"+alices, "await", "", 403)
	ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "", "", 401)
	ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "blocked", "", 401)
	ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "await", "", 403)
	ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "alice-fcreate", "", 403)
	ts.expectStatus("DELETE", "/api/v2/folder/nope0000", "alice", "", 404)
	if field(ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "bob", "", 200), "success") != false || ts.a.Store.FolderByKey(alices) == nil {
		t.Error("another user deleted the folder")
	}
	// An admin may delete anyone's folder
	if field(ts.expectStatus("DELETE", "/api/v2/folder/"+bobs, "admin", "", 200), "success") != true || ts.a.Store.FolderByKey(bobs) != nil {
		t.Error("admin couldn't delete another user's folder")
	}
	// The owner may delete with a token holding folders:delete
	if field(ts.expectStatus("DELETE", "/api/v2/folder/"+alices, "alice-fdel", "", 200), "success") != true {
		t.Error("owner's token couldn't delete")
	}

	// With PASTEFY_LOGIN_REQUIRED a signed-out visitor can't read a folder
	ro := newTestServer(t, "PASTEFY_LOGIN_REQUIRED=true")
	f := field(ro.expectStatus("POST", "/api/v2/folder", "alice", `{"name":"f"}`, 200), "folder")
	ro.expectStatus("GET", "/api/v2/folder/"+field(f, "id").(string), "", "", 401)
	ro.expectStatus("GET", "/api/v2/folder/"+field(f, "id").(string), "bob", "", 200)
	ro.expectStatus("GET", "/api/v2/folder/"+field(f, "id").(string), "blocked", "", 401)
	open := newTestServer(t)
	g := field(open.expectStatus("POST", "/api/v2/folder", "alice", `{"name":"f"}`, 200), "folder")
	open.expectStatus("GET", "/api/v2/folder/"+field(g, "id").(string), "", "", 200)
}

func TestFolderPrivatePastesOwnerOnly(t *testing.T) {
	ts := newTestServer(t)
	id := field(field(ts.expectStatus("POST", "/api/v2/folder", "alice", `{"name":"f"}`, 200), "folder"), "id").(string)
	for i, vis := range []string{store.VisibilityPrivate, store.VisibilityPublic, store.VisibilityUnlisted} {
		p := ts.savePaste("fp"+strings.ToLower(vis[:4])+"00", "alice001", vis, i)
		p.Folder = &id
		if err := ts.a.Store.SavePaste(p); err != nil {
			t.Fatal(err)
		}
	}
	// Unlisted pastes are listed only to the owner and admins; anyone else needs the paste's own link
	for key, want := range map[string]int{"alice": 3, "bob": 1, "admin": 2, "": 1} {
		v := ts.expectStatus("GET", "/api/v2/folder/"+id, key, "", 200)
		if n := len(field(v, "pastes").([]any)); n != want {
			t.Errorf("%q sees %d pastes, want %d", key, n, want)
		}
	}
	// The overview never shows private pastes inside folders, even to the owner (as in the Java server)
	ov := ts.expectStatus("GET", "/api/v2/user/overview", "alice", "", 200)
	if n := len(field(field(ov, "folder").([]any)[0], "pastes").([]any)); n != 2 {
		t.Errorf("overview folder lists %d pastes, want 2", n)
	}
	// The folder tree is the owner's own, so it does
	tree := ts.expectStatus("GET", "/api/v2/user/folders", "alice", "", 200).([]any)
	if n := len(field(tree[0], "pastes").([]any)); n != 3 {
		t.Errorf("tree lists %d pastes, want 3", n)
	}
	tree = ts.expectStatus("GET", "/api/v2/user/folders?hide_pastes", "alice", "", 200).([]any)
	if field(tree[0], "pastes") != nil {
		t.Errorf("hide_pastes: %v", tree[0])
	}
}

func TestAdminRouteAccess(t *testing.T) {
	ts := newTestServer(t)
	ts.addKey("admin-api", "admin001", store.AuthKeyAPI, "")
	ts.addKey("admin-none", "admin001", store.AuthKeyAccessToken, "[]")
	routes := []struct{ method, path, body string }{
		{"GET", "/api/v2/admin/users", ""},
		{"GET", "/api/v2/admin/users/bob00001", ""},
		{"PUT", "/api/v2/admin/users/bob00001", `{"name":"Bobby"}`},
		{"DELETE", "/api/v2/admin/users/nobody01", ""},
	}
	refused := []struct {
		key  string
		want int
	}{
		{"", 401},
		{"alice", 403},
		{"alice-api", 403},
		{"blocked", 403},
		{"await", 403},
		{"admin-none", 403},
	}
	for _, r := range routes {
		for _, k := range refused {
			v := ts.expectStatus(r.method, r.path, k.key, r.body, k.want)
			if k.want == 403 && field(v, "exception") != "PermissionsDeniedException" {
				t.Errorf("%s %s as %q: %v", r.method, r.path, k.key, v)
			}
		}
	}
	if u := ts.a.Store.UserByID("bob00001"); store.Deref(u.Name) != "BOB" {
		t.Errorf("a refused edit changed the user: %v", store.Deref(u.Name))
	}
	// An admin's API key holds every admin permission
	ts.expectStatus("GET", "/api/v2/admin/users", "admin-api", "", 200)
	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin-api", `{"name":"Bobby"}`, 200)
	ts.expectStatus("DELETE", "/api/v2/admin/users/nobody01", "admin-api", "", 404)
	ts.expectStatus("PUT", "/api/v2/admin/users/bob00001", "admin", `not json`, 400)
	ts.expectStatus("GET", "/api/v2/admin/users?page=x", "admin", "", 400)

	// Demoting an admin takes their access away at once
	ts.expectStatus("PUT", "/api/v2/admin/users/admin001", "admin", `{"type":"USER"}`, 200)
	ts.expectStatus("GET", "/api/v2/admin/users", "admin", "", 403)
}

func TestPublicTagsAndUsers(t *testing.T) {
	ts := newTestServer(t)
	for i, tag := range []string{"rare", "common", "common", "common", "mid", "mid"} {
		p := ts.savePaste("tagp000"+string(rune('a'+i)), "alice001", store.VisibilityPublic, i)
		ts.a.Store.AddTag(p, tag)
	}
	if got := tagNames(t, ts.expectStatus("GET", "/api/v2/public/tags", "", "", 200)); got != "common,mid,rare" {
		t.Errorf("most used first: %s", got)
	}
	if got := tagNames(t, ts.expectStatus("GET", "/api/v2/public/tags?page_limit=1&page=2", "", "", 200)); got != "mid" {
		t.Errorf("page 2: %s", got)
	}
	if got := tagNames(t, ts.expectStatus("GET", "/api/v2/public/tags?search=ra", "", "", 200)); got != "rare" {
		t.Errorf("search: %s", got)
	}
	ts.expectStatus("GET", "/api/v2/public/tags?page=x", "", "", 400)
	tag := ts.expectStatus("GET", "/api/v2/public/tags/common", "blocked", "", 200)
	if field(tag, "paste_count") != float64(3) {
		t.Errorf("tag: %v", tag)
	}
	u := ts.expectStatus("GET", "/api/v2/public/user/alice", "", "", 200).(map[string]any)
	if u["id"] != "alice001" || u["name"] != "alice" || u["display_name"] != "ALICE" || len(u) != 3 {
		t.Errorf("public user shows %v", u)
	}

	off := newTestServer(t, "PASTEFY_PUBLIC_PASTES=false")
	for _, path := range []string{"/api/v2/public/tags", "/api/v2/public/tags/x", "/api/v2/public/user/alice"} {
		for _, key := range []string{"", "alice", "admin"} {
			v := off.expectStatus("GET", path, key, "", 403)
			if field(v, "exception") != "FeatureDisabledException" {
				t.Errorf("%s as %q: %v", path, key, v)
			}
		}
	}
	if off.a.Store.TagByName("x") != nil {
		t.Error("a refused request created a tag")
	}
}

func tagNames(t *testing.T, v any) string {
	t.Helper()
	var out []string
	for _, x := range v.([]any) {
		out = append(out, field(x, "tag").(string))
	}
	return strings.Join(out, ",")
}

// Admin visibility changes go through PUT /api/v2/paste/{id} (pastes package); checked here with both areas' routes.
func TestAdminVisibilityChanges(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	ts.addKey("admin-api", "admin001", store.AuthKeyAPI, "")
	ts.savePaste("alicep01", "alice001", store.VisibilityPublic, 1)
	ts.savePaste("anonp001", "", store.VisibilityUnlisted, 2)
	vis := func(key string) string { return store.Deref(ts.a.Store.PasteByKey(key).Visibility) }
	body := func(v string) string { return `{"visibility":"` + v + `"}` }

	cases := []struct {
		name, key, paste, to string
		status               int
		after                string
	}{
		{"signed out", "", "alicep01", "UNLISTED", 401, "PUBLIC"},
		{"another user", "bob", "alicep01", "UNLISTED", 403, "PUBLIC"},
		{"another user on an anonymous paste", "bob", "anonp001", "PUBLIC", 403, "UNLISTED"},
		{"blocked", "blocked", "alicep01", "UNLISTED", 401, "PUBLIC"},
		{"waiting for access", "await", "alicep01", "UNLISTED", 403, "PUBLIC"},
		{"admin token without pastes scope", "admin-read", "alicep01", "UNLISTED", 403, "PUBLIC"},
		{"unknown visibility", "admin", "alicep01", "SECRET", 400, "PUBLIC"},
		{"admin makes a user's paste private", "admin", "alicep01", "PRIVATE", 200, "PRIVATE"},
		{"admin makes it public again", "admin", "alicep01", "PUBLIC", 200, "PUBLIC"},
		{"admin's API key", "admin-api", "alicep01", "UNLISTED", 200, "UNLISTED"},
		{"admin lists an anonymous paste", "admin", "anonp001", "PUBLIC", 200, "PUBLIC"},
		{"no owner: private refused even for an admin", "admin", "anonp001", "PRIVATE", 400, "PUBLIC"},
		{"owner makes their paste private", "alice", "alicep01", "PRIVATE", 200, "PRIVATE"},
	}
	for _, c := range cases {
		v := ts.expectStatus("PUT", "/api/v2/paste/"+c.paste, c.key, body(c.to), c.status)
		if got := vis(c.paste); got != c.after {
			t.Errorf("%s: visibility %s, want %s (%v)", c.name, got, c.after, v)
		}
	}
	// The owner still opens the private paste; others can't
	ts.expectStatus("GET", "/api/v2/paste/alicep01", "alice", "", 200)
	ts.expectStatus("GET", "/api/v2/paste/alicep01", "bob", "", 403)
	ts.expectStatus("PUT", "/api/v2/paste/nope0000", "admin", body("PUBLIC"), 404)
}

// TestAdminPastesStorageFilter checks the admin Pastes page's "Stored in S3" filter (?storage=s3), which sends
// {"$and":[{"storageType":"S3"}]}, and that the owner and admins still see a starred paste made private.
func TestAdminPastesStorageFilter(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	ts.savePaste("db000001", "bob00001", store.VisibilityPublic, 1)
	ts.savePaste("s3000001", "bob00001", store.VisibilityPublic, 2)
	if _, err := ts.a.DB.Exec("UPDATE `pastefy_pastes` SET `storage_type` = 'S3' WHERE `key` = 's3000001'"); err != nil {
		t.Fatal(err)
	}
	filter := url.QueryEscape(`{"$and":[{"storageType":"S3"}]}`)
	for _, tt := range []struct {
		name, query string
		want        []string
	}{
		{"storageType", "filters=" + filter, []string{"s3000001"}},
		{"storageType DATABASE", "filters=" + url.QueryEscape(`{"storageType":"DATABASE"}`), []string{"db000001"}},
	} {
		got := ids(t, ts.expectStatus("GET", "/api/v2/paste?"+tt.query, "admin", "", 200))
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
	// Column names aren't list fields (as in the Java server, only the API names are accepted)
	ts.expectStatus("GET", "/api/v2/paste?filters="+url.QueryEscape(`{"storage_type":"DATABASE"}`), "admin", "", 400)

	ts.savePaste("bpriv002", "bob00001", store.VisibilityPrivate, 3)
	ts.star("alice001", "bpriv002")
	for _, who := range []string{"bob", "admin"} {
		found := false
		for _, id := range ids(t, ts.expectStatus("GET", "/api/v2/paste", who, "", 200)) {
			found = found || id == "bpriv002"
		}
		if !found {
			t.Errorf("%s should still see the private paste in the paste list", who)
		}
	}
}

// TestLoginRequiredHidesPublicLists checks that with PASTEFY_LOGIN_REQUIRED=true the tag lists, public profiles and
// the folder list need a signed-in user (blocked and waiting accounts don't count), as in the Java fork.
func TestLoginRequiredHidesPublicLists(t *testing.T) {
	paths := []string{"/api/v2/public/tags", "/api/v2/public/tags/go", "/api/v2/public/user/alice", "/api/v2/folder"}
	ts := newTestServer(t, "PASTEFY_LOGIN_REQUIRED=true")
	for _, p := range paths {
		for _, who := range []string{"", "blocked", "await"} {
			v := ts.expectStatus("GET", p, who, "", 401)
			if got := field(v, "exception"); got != "AuthenticationException" {
				t.Errorf("GET %s as %q: exception %v", p, who, got)
			}
		}
		ts.expectStatus("GET", p, "alice", "", 200)
	}
	// Without it, the public lists stay open and the folder list answers as before (403 without a user id)
	open := newTestServer(t)
	for _, p := range paths[:3] {
		open.expectStatus("GET", p, "", "", 200)
	}
	open.expectStatus("GET", "/api/v2/folder", "", "", 403)
}

// TestHugeFilterIndexIsHarmless checks that a filter with a huge array index, which once made the server allocate
// a huge array and crash, is answered normally for a signed-out visitor.
func TestHugeFilterIndexIsHarmless(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	ts.expectStatus("GET", "/api/v2/public-pastes?filter[$or][4000000000][title]=x", "", "", 200)
	// A list value for a field is refused, as in the Java server
	ts.expectStatus("GET", "/api/v2/public-pastes?filter[title][99999999999999999999]=x", "", "", 400)
}

// TestListFieldAllowlist checks that a paste list accepts filters and sorts only on the Java server's fixed list of
// paste fields, and refuses any other field (such as the owner's email in the search index) with 400.
func TestListFieldAllowlist(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	q := func(s string) string { return url.QueryEscape(s) }
	for _, tt := range []struct {
		query, message string
	}{
		{"sort=user.eMail", `Can't sort by "user.eMail"`},
		{"sort=createdAt,id", `Can't sort by "id"`},
		{"sort=", `Can't sort by ""`},
		{"filters=" + q(`{"user.eMail":{"$gt":"a"}}`), `Can't filter by "user.eMail"`},
		{"filters=" + q(`{"$or":[{"title":"x"},{"user.authId":"y"}]}`), `Can't filter by "user.authId"`},
		{"filter[starredBy]=alice001", `Can't filter by "starredBy"`},
		{"filters=" + q(`{"title":{"$regex":"x"}}`), `Unknown filter operator "$regex"`},
		{"filters=" + q(`{"title":["a","b"]}`), `Invalid filter for "title"`},
		{"filters=" + q(`{"$and":["x"]}`), "Invalid filters"},
	} {
		v := ts.expectStatus("GET", "/api/v2/public-pastes?"+tt.query, "", "", 400)
		if got := field(v, "message"); got != tt.message {
			t.Errorf("%s: message %v, want %q", tt.query, got, tt.message)
		}
	}
	for _, query := range []string{"sort=%2Btitle", "sort=engagementScore,updatedAt,expireAt",
		"filters=" + q(`{"$and":[{"folder":{"$null":true}},{"encrypted":"false"},{"type":"PASTE"}]}`),
		"filter[userId]=alice001", "filters=" + q(`{"createdAt":{"$gt":"2020-01-01 00:00:00"}}`)} {
		ts.expectStatus("GET", "/api/v2/public-pastes?"+query, "", "", 200)
	}
}
