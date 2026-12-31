package api

// Tests of the Dec 31 fixes mirrored from the Java fork (4eb4c26, b1449ba): folders list only Public pastes to
// anyone but their owner and admins, forks hide a non-public original, deleting a user unfiles other people's pastes
// from their folders, and bad page numbers and unknown users are 400 and 404 instead of 500.

import (
	"sort"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

func pasteIDs(v any) []string {
	out := []string{}
	if l, ok := v.([]any); ok {
		for _, p := range l {
			out = append(out, field(p, "id").(string))
		}
	}
	sort.Strings(out)
	return out
}

// TestFolderListsOnlyPublicToOthers: GET /api/v2/folder/{id} lists Unlisted pastes only to the folder's owner and
// admins, in subfolders too; Private ones only to the owner. The owner's own lists keep showing Unlisted pastes.
func TestFolderListsOnlyPublicToOthers(t *testing.T) {
	ts := newTestServer(t)
	newFolder := func(body string) string {
		return field(field(ts.expectStatus("POST", "/api/v2/folder", "alice", body, 200), "folder"), "id").(string)
	}
	top := newFolder(`{"name":"top"}`)
	sub := newFolder(`{"name":"sub","parent":"` + top + `"}`)
	file := func(key, folder, owner, vis string, minute int) {
		p := ts.savePaste(key, owner, vis, minute)
		p.Folder = &folder
		if err := ts.a.Store.SavePaste(p); err != nil {
			t.Fatal(err)
		}
	}
	file("tpub0001", top, "alice001", store.VisibilityPublic, 1)
	file("tunl0001", top, "alice001", store.VisibilityUnlisted, 2)
	file("tpriv001", top, "alice001", store.VisibilityPrivate, 3)
	file("spub0001", sub, "alice001", store.VisibilityPublic, 4)
	file("sunl0001", sub, "alice001", store.VisibilityUnlisted, 5)
	// Filed in alice's folder by an admin: alice sees it unless it's private
	file("bunl0001", top, "bob00001", store.VisibilityUnlisted, 6)
	file("bpriv001", top, "bob00001", store.VisibilityPrivate, 7)

	cases := []struct {
		name, key string
		top, sub  []string
	}{
		{"owner", "alice", []string{"bunl0001", "tpriv001", "tpub0001", "tunl0001"}, []string{"spub0001", "sunl0001"}},
		{"admin", "admin", []string{"bunl0001", "tpub0001", "tunl0001"}, []string{"spub0001", "sunl0001"}},
		{"other user", "bob", []string{"tpub0001"}, []string{"spub0001"}},
		{"signed out", "", []string{"tpub0001"}, []string{"spub0001"}},
		{"owner's key without pastes:read is still the owner for folders", "alice-folders", []string{"bunl0001", "tpriv001", "tpub0001", "tunl0001"}, []string{"spub0001", "sunl0001"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := ts.expectStatus("GET", "/api/v2/folder/"+top, c.key, "", 200)
			if got := pasteIDs(field(v, "pastes")); joinIDs(got) != joinIDs(c.top) {
				t.Errorf("top folder: %v, want %v", got, c.top)
			}
			children := field(v, "children").([]any)
			if len(children) != 1 {
				t.Fatalf("children: %v", children)
			}
			if got := pasteIDs(field(children[0], "pastes")); joinIDs(got) != joinIDs(c.sub) {
				t.Errorf("subfolder: %v, want %v", got, c.sub)
			}
		})
	}
	// The owner's overview and folder tree still show Unlisted pastes
	ov := ts.expectStatus("GET", "/api/v2/user/overview", "alice", "", 200)
	if got := pasteIDs(field(field(ov, "folder").([]any)[0], "pastes")); joinIDs(got) != joinIDs([]string{"bunl0001", "tpub0001", "tunl0001"}) {
		t.Errorf("overview: %v", got)
	}
	tree := ts.expectStatus("GET", "/api/v2/user/folders", "alice", "", 200).([]any)
	if got := pasteIDs(field(tree[0], "pastes")); joinIDs(got) != joinIDs([]string{"bunl0001", "tpriv001", "tpub0001", "tunl0001"}) {
		t.Errorf("tree: %v", got)
	}
}

// TestForkHidesNonPublicOriginal: forked_from shows only when the original is Public, or to the original's owner
// and admins. Folder listings show it to nobody in particular (as the Java server's FolderResponse).
func TestForkHidesNonPublicOriginal(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	ts.savePaste("opub0001", "alice001", store.VisibilityPublic, 1)
	ts.savePaste("ounl0001", "alice001", store.VisibilityUnlisted, 2)
	ts.savePaste("opriv001", "alice001", store.VisibilityPrivate, 3)
	gone := ts.savePaste("ogone001", "alice001", store.VisibilityPublic, 4)
	folder := field(field(ts.expectStatus("POST", "/api/v2/folder", "bob", `{"name":"forks"}`, 200), "folder"), "id").(string)
	fork := func(from string) string {
		v := ts.expectStatus("POST", "/api/v2/paste", "bob", `{"content":"fork","forked_from":"`+from+`","folder":"`+folder+`"}`, 200)
		return field(field(v, "paste"), "id").(string)
	}
	forks := map[string]string{}
	for _, o := range []string{"opub0001", "ounl0001", "opriv001", "ogone001"} {
		forks[o] = fork(o)
	}
	if err := ts.a.Store.DeletePaste(gone); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		original, viewer string
		shown            bool
	}{
		{"opub0001", "", true},
		{"opub0001", "bob", true},
		{"ounl0001", "", false},
		{"ounl0001", "bob", false}, // the fork's own owner
		{"ounl0001", "alice", true},
		{"ounl0001", "admin", true},
		{"ounl0001", "alice-api", true},
		{"opriv001", "bob", false},
		{"opriv001", "alice", true},
		{"opriv001", "admin", true},
		{"ogone001", "alice", false},
	}
	for _, c := range cases {
		v := ts.expectStatus("GET", "/api/v2/paste/"+forks[c.original], c.viewer, "", 200)
		got := field(v, "forked_from")
		if c.shown && got != c.original || !c.shown && got != nil {
			t.Errorf("fork of %s seen by %q: forked_from %v, want shown=%v", c.original, c.viewer, got, c.shown)
		}
	}
	// A key without pastes:read reads like a signed-out visitor, so it doesn't see the original either
	ts.addKey("alice-noread", "alice001", store.AuthKeyAccessToken, `["folders:read"]`)
	if got := field(ts.expectStatus("GET", "/api/v2/paste/"+forks["ounl0001"], "alice-noread", "", 200), "forked_from"); got != nil {
		t.Errorf("key without pastes:read sees forked_from %v", got)
	}
	// Lists use the signed-in user
	for _, l := range []struct {
		viewer string
		want   int
	}{{"bob", 1}, {"alice", 3}, {"admin", 3}} {
		v := ts.expectStatus("GET", "/api/v2/paste?filter[userId]=bob00001&page_limit=50", l.viewer, "", 200)
		n := 0
		for _, p := range v.([]any) {
			if field(p, "forked_from") != nil {
				n++
			}
		}
		if n != l.want {
			t.Errorf("paste list as %q: %d forks show their original, want %d", l.viewer, n, l.want)
		}
	}
	// Folder listings: only the Public original, even for the original's owner
	for _, viewer := range []string{"bob", "alice", "admin"} {
		v := ts.expectStatus("GET", "/api/v2/folder/"+folder, viewer, "", 200)
		n := 0
		for _, p := range field(v, "pastes").([]any) {
			if f := field(p, "forked_from"); f != nil {
				n++
				if f != "opub0001" {
					t.Errorf("folder as %q shows original %v", viewer, f)
				}
			}
		}
		if n != 1 {
			t.Errorf("folder as %q: %d forks show their original, want 1", viewer, n)
		}
	}
}

// TestDeleteUserUnfilesOthersPastes: deleting a user deletes their pastes and folders (subfolders too) and takes
// other people's pastes out of those folders instead of leaving them pointing at deleted folders.
func TestDeleteUserUnfilesOthersPastes(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	newFolder := func(body string) string {
		return field(field(ts.expectStatus("POST", "/api/v2/folder", "alice", body, 200), "folder"), "id").(string)
	}
	top := newFolder(`{"name":"top"}`)
	sub := newFolder(`{"name":"sub","parent":"` + top + `"}`)
	ts.savePaste("apub0001", "alice001", store.VisibilityPublic, 1)
	ts.savePaste("bpub0001", "bob00001", store.VisibilityPublic, 2)
	ts.savePaste("bpriv001", "bob00001", store.VisibilityPrivate, 3)
	ts.expectStatus("PUT", "/api/v2/paste/apub0001", "alice", `{"folder":"`+sub+`"}`, 200)
	ts.expectStatus("PUT", "/api/v2/paste/bpub0001", "admin", `{"folder":"`+top+`"}`, 200)
	ts.expectStatus("PUT", "/api/v2/paste/bpriv001", "admin", `{"folder":"`+sub+`"}`, 200)

	ts.expectStatus("DELETE", "/api/v2/admin/users/alice001", "admin", "", 200)
	for _, c := range []struct {
		key    string
		exists bool
	}{{"apub0001", false}, {"bpub0001", true}, {"bpriv001", true}} {
		p := ts.a.Store.PasteByKey(c.key)
		if (p != nil) != c.exists {
			t.Errorf("%s exists=%v, want %v", c.key, p != nil, c.exists)
			continue
		}
		if p != nil && p.Folder != nil {
			t.Errorf("%s still in folder %s", c.key, *p.Folder)
		}
	}
	for _, f := range []string{top, sub} {
		if ts.a.Store.FolderByKey(f) != nil {
			t.Errorf("folder %s not deleted", f)
		}
	}
}

// TestBadPageAndUnknownUser: page and page_limit that aren't whole numbers of at least 1 are 400 with the Java
// server's message on every paged list; a blank one is the default. Unknown users on the admin endpoints are 404.
func TestBadPageAndUnknownUser(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) }, "PASTEFY_LIST_PASTES=true")
	lists := []struct{ path, key string }{
		{"/api/v2/paste", ""},
		{"/api/v2/public-pastes", ""},
		{"/api/v2/public-pastes/latest", ""},
		{"/api/v2/public/tags", ""},
		{"/api/v2/folder", "admin"},
		{"/api/v2/admin/users", "admin"},
		{"/api/v2/user/pastes", "alice"},
		{"/api/v2/user/starred-pastes", "alice"},
		{"/api/v2/user/overview", "alice"},
		{"/api/v2/user/sharedpastes", "alice"},
	}
	values := []struct {
		query  string
		status int
		msg    string
	}{
		{"page=0", 400, "'page' must be a whole number of at least 1"},
		{"page=-1", 400, "'page' must be a whole number of at least 1"},
		{"page=abc", 400, "'page' must be a whole number of at least 1"},
		{"page=2147483648", 400, "'page' must be a whole number of at least 1"},
		{"page=", 200, ""},
		{"page=2", 200, ""},
	}
	pageLimited := map[string]bool{"/api/v2/user/overview": false, "/api/v2/user/sharedpastes": false}
	for _, l := range lists {
		for _, v := range values {
			ts.checkError(t, "GET", l.path+"?"+v.query, l.key, v.status, v.msg)
		}
		if _, only := pageLimited[l.path]; only {
			continue // these lists have no page_limit
		}
		ts.checkError(t, "GET", l.path+"?page_limit=0", l.key, 400, "'page_limit' must be a whole number of at least 1")
		ts.checkError(t, "GET", l.path+"?page_limit=x", l.key, 400, "'page_limit' must be a whole number of at least 1")
		ts.checkError(t, "GET", l.path+"?page_limit=", l.key, 200, "")
	}

	for _, c := range []struct{ method, body string }{{"GET", ""}, {"DELETE", ""}, {"PUT", `{"name":"New name"}`}} {
		ts.checkError(t, c.method, "/api/v2/admin/users/nobody00", "admin", 404, "Resource not found")
	}
	// A body that fails its field rules is 400, not 500
	ts.checkError(t, "PUT", "/api/v2/admin/users/alice001", "admin", 400, "")
	ts.checkError(t, "POST", "/api/v2/paste", "alice", 400, "")
}

// checkError sends the request and checks the status and, when msg isn't "", the error message.
func (ts *testServer) checkError(t *testing.T, method, path, key string, status int, msg string) {
	t.Helper()
	body := ""
	switch {
	case method == "PUT" && path == "/api/v2/admin/users/alice001":
		body = `{"name":"x"}` // too short
	case method == "PUT":
		body = `{"name":"New name"}`
	case method == "POST":
		body = `{"title":"no content"}`
	}
	got, _, v := ts.do(method, path, key, body)
	if got != status {
		t.Errorf("%s %s: status %d, want %d (%v)", method, path, got, status, v)
		return
	}
	if msg != "" && field(v, "message") != msg {
		t.Errorf("%s %s: message %v, want %q", method, path, field(v, "message"), msg)
	}
}

func joinIDs(v any) string {
	if l, ok := v.([]string); ok {
		s := ""
		for i, x := range l {
			if i > 0 {
				s += ","
			}
			s += x
		}
		return s
	}
	return ""
}
