package api

import (
	"sort"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// TestMovePasteToFolder covers filing a paste with PUT /api/v2/paste/{id} and "folder": admins can file any paste
// (text or file upload) in any user's folder and the paste keeps its owner; others only use their own folders.
func TestMovePasteToFolder(t *testing.T) {
	ts := newTestServerWith(t, func(a *app.App) { pastes.Register(a) })
	newFolder := func(who, name string) string {
		return field(field(ts.expectStatus("POST", "/api/v2/folder", who, `{"name":"`+name+`"}`, 200), "folder"), "id").(string)
	}
	aliceF := newFolder("alice", "alice folder")
	bobF := newFolder("bob", "bob folder")
	folderOf := func(key string) string {
		p := ts.a.Store.PasteByKey(key)
		if p == nil {
			t.Fatalf("paste %s is gone", key)
		}
		if store.Deref(p.UserID) != "bob00001" && key[0] == 'b' {
			t.Errorf("paste %s changed owner to %q", key, store.Deref(p.UserID))
		}
		return store.Deref(p.Folder)
	}
	ts.savePaste("bpub0001", "bob00001", store.VisibilityPublic, 1)
	ts.savePaste("bpriv001", "bob00001", store.VisibilityPrivate, 2)
	file := ts.savePaste("bfile001", "bob00001", store.VisibilityUnlisted, 3)
	file.Type = store.Ptr(store.PasteTypeFile)
	if err := ts.a.Store.UpdatePasteRow(file); err != nil {
		t.Fatal(err)
	}
	ts.savePaste("apub0001", "alice001", store.VisibilityPrivate, 4)

	steps := []struct {
		name, who, key, body string
		status               int
		folder               string
	}{
		{"admin files bob's paste in alice's folder", "admin", "bpub0001", `{"folder":"` + aliceF + `"}`, 200, aliceF},
		{"admin files bob's file upload in alice's folder", "admin", "bfile001", `{"folder":"` + aliceF + `"}`, 200, aliceF},
		{"admin files bob's private paste in alice's folder", "admin", "bpriv001", `{"folder":"` + aliceF + `"}`, 200, aliceF},
		{"owner edits the paste without moving it (folder unchanged isn't re-checked)", "bob", "bpub0001", `{"title":"t","folder":"` + aliceF + `"}`, 200, aliceF},
		{"unknown folder", "admin", "bpub0001", `{"folder":"nofolder"}`, 400, aliceF},
		{"owner moves to own folder", "bob", "bfile001", `{"folder":"` + bobF + `"}`, 200, bobF},
		{"owner can't move into alice's folder", "bob", "bfile001", `{"folder":"` + aliceF + `"}`, 403, bobF},
		{"alice can't move bob's paste", "alice", "bfile001", `{"folder":"` + aliceF + `"}`, 403, bobF},
		{"empty folder unfiles", "admin", "bfile001", `{"folder":""}`, 200, ""},
		{"alice files her own paste", "alice", "apub0001", `{"folder":"` + aliceF + `"}`, 200, aliceF},
	}
	for _, s := range steps {
		ts.expectStatus("PUT", "/api/v2/paste/"+s.key, s.who, s.body, s.status)
		if got := folderOf(s.key); got != s.folder {
			t.Errorf("%s: folder %q, want %q", s.name, got, s.folder)
		}
	}

	// The folder's owner sees bob's public paste but not his private one; bob's private paste is still his
	pasteIDs := func(v any) []string {
		var out []string
		for _, p := range field(v, "pastes").([]any) {
			out = append(out, field(p, "id").(string))
		}
		sort.Strings(out)
		return out
	}
	got := pasteIDs(ts.expectStatus("GET", "/api/v2/folder/"+aliceF, "alice", "", 200))
	if want := []string{"apub0001", "bpub0001"}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("alice's folder view: %v, want %v", got, want)
	}
	ts.expectStatus("GET", "/api/v2/paste/bpriv001", "bob", "", 200)

	// Deleting the folder deletes alice's own pastes in it and unfiles bob's
	ts.expectStatus("DELETE", "/api/v2/folder/"+aliceF, "alice", "", 200)
	if ts.a.Store.PasteByKey("apub0001") != nil {
		t.Error("alice's own (private) paste in her deleted folder should be deleted")
	}
	for _, key := range []string{"bpub0001", "bpriv001"} {
		if got := folderOf(key); got != "" {
			t.Errorf("bob's paste %s should be kept and unfiled, folder %q", key, got)
		}
	}
}
