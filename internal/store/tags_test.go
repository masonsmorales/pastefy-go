package store

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCutTag(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"go", "go"},
		{strings.Repeat("a", 30), strings.Repeat("a", 30)},
		{strings.Repeat("a", 31), strings.Repeat("a", 30)},
		{strings.Repeat("é", 40), strings.Repeat("é", 30)}, // characters, not bytes
		{strings.Repeat("日", 30) + "x", strings.Repeat("日", 30)},
	}
	for _, tt := range tests {
		if got := cutTag(tt.in); got != tt.want {
			t.Errorf("cutTag(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTagListing(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		if s.TagByName("go") != nil {
			t.Fatal("tag exists before creation")
		}
		created := s.TagOrCreate("go")
		if created.Tag != "go" || Deref(created.PasteCount) != 0 {
			t.Errorf("TagOrCreate = %+v", created)
		}
		created.DisplayName = Ptr("Go")
		created.Description = Ptr("The Go language")
		must(t, s.SaveTag(created))
		// TagOrCreate on an existing tag returns it unchanged
		if again := s.TagOrCreate("go"); Deref(again.DisplayName) != "Go" || Deref(again.Description) != "The Go language" {
			t.Errorf("existing tag = %+v", again)
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_tag_listing`"); n != 1 {
			t.Errorf("%d tag rows, want 1", n)
		}
		// SaveTag inserts a tag that doesn't exist yet
		must(t, s.SaveTag(&TagListing{Tag: "rust", Icon: Ptr("🦀")}))
		if got := s.TagByName("rust"); got == nil || Deref(got.Icon) != "🦀" {
			t.Errorf("SaveTag insert = %+v", got)
		}
		// Long names are cut to 30 characters on lookup and creation
		long := strings.Repeat("x", 45)
		made := s.TagOrCreate(long)
		if made.Tag != strings.Repeat("x", 30) {
			t.Errorf("long tag stored as %q", made.Tag)
		}
		if got := s.TagByName(long); got == nil || got.Tag != made.Tag {
			t.Errorf("TagByName(long) = %+v", got)
		}
	})
}

func TestTagOrCreateAIDescription(t *testing.T) {
	t.Run("description written", func(t *testing.T) {
		s := newSQLiteStore(t)
		ai := &fakeAI{desc: "A tag about Go"}
		s.AI = ai
		s.TagOrCreate("golang")
		waitFor(t, "AI description", func() bool {
			tl := s.TagByName("golang")
			return tl != nil && Deref(tl.Description) == "A tag about Go"
		})
		// Existing tags aren't described again
		s.TagOrCreate("golang")
		if n := ai.count("describe:golang"); n != 1 {
			t.Errorf("described %d times, want once", n)
		}
	})
	for name, ai := range map[string]*fakeAI{"error": {desc: "ignored", err: errFake}, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			s := newSQLiteStore(t)
			s.AI = ai
			s.TagOrCreate("t1")
			waitFor(t, "AI call", func() bool { return ai.count("describe:t1") == 1 })
			// The goroutine has returned its answer; give it a moment to (not) write
			for i := 0; i < 5; i++ {
				time.Sleep(10 * time.Millisecond)
				if tl := s.TagByName("t1"); tl == nil || tl.Description != nil {
					t.Fatalf("tag after AI %s: %+v", name, tl)
				}
			}
		})
	}
}

func TestTagsAndCounts(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		search := &fakeSearch{}
		s.Search = search
		p1, p2 := savePaste(t, s, nil), savePaste(t, s, nil)
		if got := s.Tags(p1); got == nil || len(got) != 0 {
			t.Errorf("Tags of an untagged paste = %#v, want an empty slice", got)
		}
		s.AddTag(p1, "go")
		s.AddTag(p1, "web")
		s.AddTag(p2, "go")
		if got := s.Tags(p1); !reflect.DeepEqual(got, []string{"go", "web"}) {
			t.Errorf("Tags(p1) = %v", got)
		}
		count := func(tag string) int { return Deref(s.TagByName(tag).PasteCount) }
		if count("go") != 2 || count("web") != 1 {
			t.Errorf("counts go=%d web=%d, want 2 and 1", count("go"), count("web"))
		}
		waitFor(t, "search tag updates", func() bool { return search.count("tags:"+p1.Key) == 2 })

		// A long tag is cut before it is stored and counted
		long := strings.Repeat("é", 35)
		s.AddTag(p2, long)
		if got := s.Tags(p2); len(got) != 2 || got[1] != strings.Repeat("é", 30) {
			t.Errorf("Tags(p2) = %v", got)
		}
		if count(long) != 1 {
			t.Errorf("count of the cut tag = %d, want 1", count(long))
		}

		removed := s.RemoveAllTags(p1)
		if !reflect.DeepEqual(removed, []string{"go", "web"}) || len(s.Tags(p1)) != 0 || len(s.Tags(p2)) != 2 {
			t.Errorf("RemoveAllTags = %v; left p1 %v p2 %v", removed, s.Tags(p1), s.Tags(p2))
		}
		// RemoveAllTags leaves the counts to the caller; recounting brings them up to date
		for _, tag := range removed {
			s.UpdateTagCount(tag)
		}
		if count("go") != 1 || count("web") != 0 {
			t.Errorf("counts after removal go=%d web=%d, want 1 and 0", count("go"), count("web"))
		}
		// Deleting a paste removes its tags
		must(t, s.DeletePaste(p2))
		s.UpdateTagCount("go")
		if count("go") != 0 {
			t.Errorf("count after deleting the paste = %d", count("go"))
		}
		// UpdateTagCount creates a missing listing
		s.UpdateTagCount("brand-new")
		if tl := s.TagByName("brand-new"); tl == nil || Deref(tl.PasteCount) != 0 {
			t.Errorf("UpdateTagCount on a new tag: %+v", tl)
		}
	})
}

// TestUpdateTagCountLongName calls UpdateTagCount with a name longer than 30 characters directly. The listing is
// found by the cut name, so the count should be of the cut name too.
func TestUpdateTagCountLongName(t *testing.T) {
	s := newSQLiteStore(t)
	p := savePaste(t, s, nil)
	long := strings.Repeat("y", 40)
	s.AddTag(p, long) // stores and counts the cut name: count 1
	s.UpdateTagCount(long)
	if got := Deref(s.TagByName(long).PasteCount); got != 1 {
		t.Errorf("UpdateTagCount(%d-char tag) set paste_count %d, want 1 (the count must use the cut name)", len(long), got)
	}
}
