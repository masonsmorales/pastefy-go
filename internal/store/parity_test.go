package store

import (
	"net/url"
	"sort"
	"strings"
	"testing"
)

func TestPositiveInt(t *testing.T) {
	cases := []struct {
		query string
		want  int
		ok    bool
	}{
		{"", 7, true},
		{"n=", 7, true},
		{"n=" + url.QueryEscape("  "), 7, true},
		{"n=1", 1, true},
		{"n=" + url.QueryEscape(" 12 "), 12, true},
		{"n=%2B3", 3, true},
		{"n=007", 7, true},
		{"n=2147483647", 2147483647, true},
		{"n=0", 0, false},
		{"n=-1", 0, false},
		{"n=abc", 0, false},
		{"n=1.5", 0, false},
		{"n=1e3", 0, false},
		{"n=2147483648", 0, false},
	}
	for _, c := range cases {
		v, _ := url.ParseQuery(c.query)
		got, err := PositiveInt(v, "n", 7)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("%q: %d %v, want %d", c.query, got, err, c.want)
		}
		if !c.ok && (err == nil || err.Error() != "'n' must be a whole number of at least 1") {
			t.Errorf("%q: %d %v, want the error", c.query, got, err)
		}
	}
}

func keysOf(ps []*Paste) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Key)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func TestFolderPastesFor(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		owner, other := saveUser(t, s, UserTypeUser), saveUser(t, s, UserTypeUser)
		f := NewFolder()
		f.UserID = &owner.ID
		if err := s.SaveFolder(f); err != nil {
			t.Fatal(err)
		}
		mk := func(key, user, vis string) {
			savePaste(t, s, func(p *Paste) {
				p.Key, p.UserID, p.Folder = key, Ptr(user), f.Key
				p.Visibility = nil // a NULL visibility reads as Unlisted
				if vis != "" {
					p.Visibility = Ptr(vis)
				}
			})
		}
		mk("opub", owner.ID, VisibilityPublic)
		mk("ounl", owner.ID, VisibilityUnlisted)
		mk("opriv", owner.ID, VisibilityPrivate)
		mk("onull", owner.ID, "")
		mk("xunl", other.ID, VisibilityUnlisted)
		mk("xpriv", other.ID, VisibilityPrivate)
		cases := []struct {
			name              string
			private, unlisted bool
			want              string
		}{
			{"owner", true, true, "onull,opriv,opub,ounl,xunl"},
			{"admin", false, true, "onull,opub,ounl,xunl"},
			{"anyone else", false, false, "opub"},
			{"anyone else, private flag ignored", true, false, "opub"},
		}
		for _, c := range cases {
			if got := keysOf(s.FolderPastesFor(f, c.private, c.unlisted)); got != c.want {
				t.Errorf("%s: %s, want %s", c.name, got, c.want)
			}
		}
		if got := keysOf(s.FolderPastes(f, false)); got != "onull,opub,ounl,xunl" {
			t.Errorf("FolderPastes: %s", got)
		}
	})
}

func TestDeletePasteUpdatesTagCounts(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		a, b := savePaste(t, s, nil), savePaste(t, s, nil)
		for _, tag := range []string{"go", "java"} {
			s.AddTag(a, tag)
		}
		s.AddTag(b, "go")
		count := func(tag string) int { return Deref(s.TagByName(tag).PasteCount) }
		steps := []struct {
			del      *Paste
			go_, jav int
		}{{nil, 2, 1}, {a, 1, 0}, {b, 0, 0}}
		for _, st := range steps {
			if st.del != nil {
				if err := s.DeletePaste(st.del); err != nil {
					t.Fatal(err)
				}
			}
			if count("go") != st.go_ || count("java") != st.jav {
				t.Errorf("after deleting %v: go %d java %d, want %d %d", st.del != nil, count("go"), count("java"), st.go_, st.jav)
			}
		}
	})
}

func TestDeleteUserUnfilesOthersPastes(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		gone, keep := saveUser(t, s, UserTypeUser), saveUser(t, s, UserTypeUser)
		top := NewFolder()
		top.UserID = &gone.ID
		if err := s.SaveFolder(top); err != nil {
			t.Fatal(err)
		}
		sub := NewFolder()
		sub.UserID, sub.Parent = &gone.ID, top.Key
		if err := s.SaveFolder(sub); err != nil {
			t.Fatal(err)
		}
		own := savePaste(t, s, func(p *Paste) { p.UserID, p.Folder = &gone.ID, top.Key })
		inTop := savePaste(t, s, func(p *Paste) { p.UserID, p.Folder = &keep.ID, top.Key })
		inSub := savePaste(t, s, func(p *Paste) {
			p.UserID, p.Folder, p.Visibility = &keep.ID, sub.Key, Ptr(VisibilityPrivate)
		})
		if err := s.DeleteUser(gone); err != nil {
			t.Fatal(err)
		}
		if s.PasteByKey(own.Key) != nil {
			t.Error("the deleted user's paste is still there")
		}
		for _, p := range []*Paste{inTop, inSub} {
			got := s.PasteByKey(p.Key)
			if got == nil || got.Folder != nil {
				t.Errorf("paste %s: %+v, want kept with no folder", p.Key, got)
			}
		}
		if s.FolderByKey(Deref(top.Key)) != nil || s.FolderByKey(Deref(sub.Key)) != nil {
			t.Error("folders not deleted")
		}
	})
}
