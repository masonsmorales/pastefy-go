package store

import (
	"sort"
	"testing"
)

func saveFolder(t *testing.T, s *Store, userID string, parent *Folder, name string) *Folder {
	t.Helper()
	f := NewFolder()
	f.UserID = Ptr(userID)
	f.Name = Ptr(name)
	if parent != nil {
		f.Parent = parent.Key
	}
	if err := s.SaveFolder(f); err != nil {
		t.Fatalf("SaveFolder: %v", err)
	}
	return f
}

func pasteIn(t *testing.T, s *Store, f *Folder, visibility *string) *Paste {
	t.Helper()
	return savePaste(t, s, func(p *Paste) {
		p.Folder = f.Key
		p.UserID = f.UserID
		p.Visibility = visibility
	})
}

func folderNames(fs []*Folder) []string {
	var out []string
	for _, f := range fs {
		out = append(out, Deref(f.Name))
	}
	sort.Strings(out)
	return out
}

func TestFoldersCRUD(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		f := NewFolder()
		if len(Deref(f.Key)) != 8 || f.Name == nil || *f.Name != "" {
			t.Fatalf("NewFolder = %+v", f)
		}
		f.UserID = Ptr("user0001")
		f.Name = Ptr("Root")
		must(t, s.SaveFolder(f))
		if f.ID == 0 || f.CreatedAt.IsZero() {
			t.Fatalf("after insert %+v", f)
		}
		created := f.CreatedAt
		got := s.FolderByKey(*f.Key)
		if got == nil || Deref(got.Name) != "Root" || got.Parent != nil || !got.CreatedAt.Equal(created) {
			t.Fatalf("FolderByKey = %+v", got)
		}
		got.Name = Ptr("Renamed")
		must(t, s.SaveFolder(got))
		if again := s.FolderByKey(*f.Key); Deref(again.Name) != "Renamed" || !again.CreatedAt.Equal(created) {
			t.Errorf("after update %+v", again)
		}
		if s.FolderByKey("missing0") != nil {
			t.Error("missing folder found")
		}
		if bad := s.Folders("WHERE ("); bad != nil {
			t.Errorf("invalid query returned %v", bad)
		}
	})
}

func TestFolderTree(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		a := saveFolder(t, s, "user0001", nil, "a")
		b := saveFolder(t, s, "user0001", nil, "b")
		a1 := saveFolder(t, s, "user0001", a, "a1")
		saveFolder(t, s, "user0001", a, "a2")
		saveFolder(t, s, "user0001", a1, "a1x")
		saveFolder(t, s, "user0002", nil, "other user's")

		if got := folderNames(s.RootFolders("user0001")); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Errorf("RootFolders = %v", got)
		}
		if got := folderNames(s.RootFolders("nobody00")); len(got) != 0 {
			t.Errorf("RootFolders of a user without folders = %v", got)
		}
		if got := folderNames(s.ChildFolders(a)); len(got) != 2 || got[0] != "a1" || got[1] != "a2" {
			t.Errorf("ChildFolders(a) = %v", got)
		}
		if got := s.ChildFolders(b); len(got) != 0 {
			t.Errorf("ChildFolders(b) = %v", folderNames(got))
		}
	})
}

func TestFolderPastesVisibility(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		f := saveFolder(t, s, "user0001", nil, "f")
		other := saveFolder(t, s, "user0001", nil, "other")
		public := pasteIn(t, s, f, Ptr(VisibilityPublic))
		unlisted := pasteIn(t, s, f, Ptr(VisibilityUnlisted))
		private := pasteIn(t, s, f, Ptr(VisibilityPrivate))
		unset := pasteIn(t, s, f, nil)
		pasteIn(t, s, other, Ptr(VisibilityPublic))

		keys := func(ps []*Paste) map[string]bool {
			m := map[string]bool{}
			for _, p := range ps {
				m[p.Key] = true
			}
			return m
		}
		all := keys(s.FolderPastes(f, true))
		if len(all) != 4 || !all[public.Key] || !all[unlisted.Key] || !all[private.Key] || !all[unset.Key] {
			t.Errorf("FolderPastes(showPrivate) = %v", all)
		}
		visible := keys(s.FolderPastes(f, false))
		if len(visible) != 3 || visible[private.Key] || !visible[unset.Key] || !visible[public.Key] || !visible[unlisted.Key] {
			t.Errorf("FolderPastes(hide private) = %v (private %s)", visible, private.Key)
		}
	})
}

// TestDeleteFolder removes a three-level tree with pastes of every visibility, leaving other folders alone.
func TestDeleteFolder(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		top := saveFolder(t, s, "user0001", nil, "top")
		mid := saveFolder(t, s, "user0001", top, "mid")
		leaf := saveFolder(t, s, "user0001", mid, "leaf")
		sibling := saveFolder(t, s, "user0001", top, "sibling")
		keep := saveFolder(t, s, "user0001", nil, "keep")
		keepChild := saveFolder(t, s, "user0001", keep, "keep child")

		var doomed []*Paste
		for _, f := range []*Folder{top, mid, leaf, sibling} {
			for _, v := range []*string{Ptr(VisibilityPublic), Ptr(VisibilityUnlisted), Ptr(VisibilityPrivate), nil} {
				p := pasteIn(t, s, f, v)
				s.AddTag(p, "doomed")
				doomed = append(doomed, p)
			}
		}
		kept := []*Paste{pasteIn(t, s, keep, Ptr(VisibilityPrivate)), pasteIn(t, s, keepChild, Ptr(VisibilityPublic)), savePaste(t, s, nil)}

		if err := s.DeleteFolder(top); err != nil {
			t.Fatal(err)
		}
		for _, f := range []*Folder{top, mid, leaf, sibling} {
			if s.FolderByKey(*f.Key) != nil {
				t.Errorf("folder %s still there", Deref(f.Name))
			}
		}
		for _, f := range []*Folder{keep, keepChild} {
			if s.FolderByKey(*f.Key) == nil {
				t.Errorf("folder %s deleted", Deref(f.Name))
			}
		}
		for _, p := range doomed {
			if s.PasteByKey(p.Key) != nil {
				t.Errorf("paste %s (%s) in the deleted tree still there", p.Key, p.GetVisibility())
			}
		}
		for _, p := range kept {
			if s.PasteByKey(p.Key) == nil {
				t.Errorf("paste %s outside the tree deleted", p.Key)
			}
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_tags` WHERE `tag` = ?", "doomed"); n != 0 {
			t.Errorf("%d tags of deleted pastes left", n)
		}
		// Deleting an empty folder works too
		must(t, s.DeleteFolder(keepChild))
		if s.FolderByKey(*keepChild.Key) != nil || s.FolderByKey(*keep.Key) == nil {
			t.Error("empty folder delete removed the wrong folder")
		}
	})
}
