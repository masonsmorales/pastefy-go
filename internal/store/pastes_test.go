package store

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNewPasteDefaults(t *testing.T) {
	p := NewPaste()
	if len(p.Key) != 8 || p.ID != 0 {
		t.Errorf("key %q id %d", p.Key, p.ID)
	}
	if p.IsEncrypted() || p.GetType() != PasteTypePaste || !p.IsPublic() || p.GetStorageType() != StorageDatabase ||
		Deref(p.Version) != 0 || Deref(p.IndexedInElastic) || Deref(p.Length) != 0 {
		t.Errorf("defaults %+v", p)
	}
	if NewPaste().Key == p.Key {
		t.Error("two new pastes share a key")
	}
}

func TestSavePasteInsertAndUpdate(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		p := NewPaste()
		p.Title = Ptr("Title")
		p.SetContent("hello")
		p.UserID = Ptr("user0001")
		p.Visibility = Ptr(VisibilityPrivate)
		p.IndexedInElastic = Ptr(true)
		before := Now()
		if err := s.SavePaste(p); err != nil {
			t.Fatal(err)
		}
		if p.ID == 0 {
			t.Fatal("ID not filled in")
		}
		if Deref(p.Version) != 1 || Deref(p.IndexedInElastic) {
			t.Errorf("after insert: version %d indexed %v", Deref(p.Version), Deref(p.IndexedInElastic))
		}
		if p.CreatedAt == nil || p.UpdatedAt == nil || p.CreatedAt.Before(before) || !p.CreatedAt.Equal(*p.UpdatedAt) {
			t.Errorf("timestamps %v %v", p.CreatedAt, p.UpdatedAt)
		}
		created := *p.CreatedAt

		got := s.PasteByKey(p.Key)
		if got == nil {
			t.Fatal("PasteByKey: not found")
		}
		if got.ID != p.ID || Deref(got.Title) != "Title" || s.Content(got, false) != "hello" || !got.IsPrivate() ||
			Deref(got.UserID) != "user0001" || Deref(got.Length) != 5 || Deref(got.Hash) != SHA256Hex([]byte("hello")) {
			t.Errorf("read back %+v", got)
		}
		if !got.CreatedAt.Equal(created) {
			t.Errorf("created_at read back %v, want %v", got.CreatedAt, created)
		}
		if byID := s.PasteByID(p.ID); byID == nil || byID.Key != p.Key {
			t.Errorf("PasteByID = %+v", byID)
		}

		// Update: version goes up, created_at stays
		got.Title = Ptr("New")
		got.CreatedAt = Ptr(created)
		if err := s.SavePaste(got); err != nil {
			t.Fatal(err)
		}
		again := s.PasteByKey(p.Key)
		if Deref(again.Title) != "New" || Deref(again.Version) != 2 || !again.CreatedAt.Equal(created) {
			t.Errorf("after update: %+v", again)
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_pastes`"); n != 1 {
			t.Errorf("%d rows after insert and update, want 1", n)
		}

		// UpdatePasteRow writes the row without touching version or timestamps
		again.Title = Ptr("Row")
		if err := s.UpdatePasteRow(again); err != nil {
			t.Fatal(err)
		}
		row := s.PasteByKey(p.Key)
		if Deref(row.Title) != "Row" || Deref(row.Version) != 2 || !row.UpdatedAt.Equal(*again.UpdatedAt) {
			t.Errorf("after UpdatePasteRow: %+v", row)
		}

		if s.PasteByKey("missing!") != nil || s.PasteByID(999999) != nil {
			t.Error("lookup of a missing paste returned a paste")
		}
	})
}

func TestPastesQuery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		a := savePaste(t, s, func(p *Paste) { p.UserID = Ptr("u1") })
		savePaste(t, s, func(p *Paste) { p.UserID = Ptr("u2") })
		c := savePaste(t, s, func(p *Paste) { p.UserID = Ptr("u1") })
		got := s.Pastes("WHERE `user_id` = ? ORDER BY `id`", "u1")
		if len(got) != 2 || got[0].Key != a.Key || got[1].Key != c.Key {
			t.Errorf("Pastes = %v", got)
		}
		if all := s.Pastes(""); len(all) != 3 {
			t.Errorf("Pastes(\"\") = %d rows", len(all))
		}
		if bad := s.Pastes("WHERE nonsense ("); bad != nil {
			t.Errorf("invalid query returned %v", bad)
		}
	})
}

// TestTimestampsRoundTripSQLite checks times are stored in UTC as ISO-8601 text and come back as the same instant,
// whatever zone they were written in.
func TestTimestampsRoundTripSQLite(t *testing.T) {
	s := newSQLiteStore(t)
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC+14", 14*3600),
		time.FixedZone("UTC-11", -11*3600),
		time.FixedZone("UTC+5:45", 5*3600+45*60),
	}
	instants := []time.Time{
		time.Date(2026, 12, 30, 23, 59, 59, 0, time.UTC),
		time.Date(2026, 3, 8, 6, 59, 59, 123456789, time.UTC),
		time.Date(1999, 12, 31, 23, 0, 0, 0, time.UTC),
		time.Date(2040, 2, 29, 12, 0, 0, 1000, time.UTC),
	}
	for _, zone := range zones {
		for _, at := range instants {
			written := at.In(zone)
			p := savePaste(t, s, func(p *Paste) { p.ExpireAt = Ptr(written) })

			var raw string
			if err := s.DB.Get(&raw, "SELECT CAST(`expire_at` AS TEXT) FROM `pastefy_pastes` WHERE `id` = ?", p.ID); err != nil {
				t.Fatal(err)
			}
			if want := at.Format("2006-01-02 15:04:05.999999999-07:00"); raw != want {
				t.Errorf("%v stored as %q, want UTC text %q", written, raw, want)
			}
			got := s.PasteByID(p.ID)
			if got.ExpireAt == nil || !got.ExpireAt.Equal(at) {
				t.Errorf("%v read back as %v", written, got.ExpireAt)
				continue
			}
			if g, w := got.ExpireAt.UTC().Format(time.RFC3339Nano), at.Format(time.RFC3339Nano); g != w {
				t.Errorf("ISO-8601 UTC %s, want %s", g, w)
			}
			if _, off := got.ExpireAt.Zone(); off != 0 {
				t.Errorf("%v read back with offset %d, want UTC", written, off)
			}
		}
	}
	// A NULL time stays nil
	p := savePaste(t, s, nil)
	if got := s.PasteByID(p.ID); got.ExpireAt != nil {
		t.Errorf("unset expire_at read back as %v", got.ExpireAt)
	}
}

func TestTimestampsRoundTripMySQL(t *testing.T) {
	db := openMySQL(t)
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	at := time.Date(2026, 12, 30, 23, 59, 59, 0, time.UTC)
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("UTC+14", 14*3600), time.FixedZone("UTC-11", -11*3600)} {
		p := savePaste(t, s, func(p *Paste) { p.ExpireAt = Ptr(at.In(zone)) })
		if got := s.PasteByID(p.ID); got.ExpireAt == nil || !got.ExpireAt.Equal(at) {
			t.Errorf("zone %v: read back %v, want %v", zone, got.ExpireAt, at)
		}
	}
}

func TestContent(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		s := &Store{}
		p := &Paste{Content: Ptr("text")}
		if s.Content(p, true) != "text" || s.Content(p, false) != "text" {
			t.Error("plain content not returned")
		}
		if s.Content(&Paste{}, false) != "" {
			t.Error("nil content not empty")
		}
	})
	t.Run("cache after ten reads", func(t *testing.T) {
		cache := newFakeCache()
		s := &Store{Cache: cache}
		p := &Paste{Key: "k1", Content: Ptr("db text")}
		for i := 1; i <= 10; i++ {
			if got := s.Content(p, true); got != "db text" {
				t.Fatalf("read %d = %q", i, got)
			}
		}
		if cache.count("set:k1") != 0 {
			t.Fatal("cached before more than ten reads")
		}
		p.Content = Ptr("changed in db")
		if got := s.Content(p, true); got != "changed in db" || cache.count("set:k1") != 1 {
			t.Errorf("11th read = %q, sets %d", got, cache.count("set:k1"))
		}
		cache.contents["k1"] = "from cache"
		cache.access["k1"] = 0
		if got := s.Content(p, true); got != "from cache" {
			t.Errorf("cached read = %q", got)
		}
		if got := s.Content(p, false); got != "changed in db" {
			t.Errorf("read without cache = %q", got)
		}
		if cache.AccessCount(p) != 1 {
			t.Errorf("read without cache counted: %d", cache.AccessCount(p))
		}
	})
	t.Run("s3", func(t *testing.T) {
		objects := newFakeObjects()
		objects.stored["k2"] = "from s3"
		s := &Store{Objects: objects}
		p := &Paste{Key: "k2", Content: Ptr(`{"ref":1}`), StorageType: Ptr(StorageS3)}
		for i := 0; i < 3; i++ {
			if got := s.Content(p, false); got != "from s3" {
				t.Fatalf("S3 content = %q", got)
			}
		}
		if n := objects.count("fetch:k2"); n != 1 {
			t.Errorf("fetched %d times, want once (cached on the paste)", n)
		}
		if p.RawContent() != `{"ref":1}` {
			t.Errorf("RawContent = %q", p.RawContent())
		}
		p.SetContent("new") // clears the cached contents and moves back to the database
		if got := s.Content(p, false); got != "new" {
			t.Errorf("after SetContent = %q", got)
		}
	})
	t.Run("s3 failure", func(t *testing.T) {
		objects := newFakeObjects()
		objects.fetchErr = errFake
		s := &Store{Objects: objects}
		p := &Paste{Key: "k3", Content: Ptr("ref"), StorageType: Ptr(StorageS3)}
		if got := s.Content(p, false); got != "" {
			t.Errorf("failed fetch = %q, want empty", got)
		}
		if p.cachedContents != nil {
			t.Error("failed fetch cached")
		}
	})
	t.Run("s3 paste without object store", func(t *testing.T) {
		p := &Paste{Content: Ptr("ref"), StorageType: Ptr(StorageS3)}
		if got := (&Store{}).Content(p, false); got != "ref" {
			t.Errorf("= %q", got)
		}
	})
}

func TestMultiPasteParts(t *testing.T) {
	s := &Store{}
	tests := []struct {
		content string
		want    []map[string]any
	}{
		{`[{"name":"a.go","contents":"package a"},{"name":"b","contents":""}]`,
			[]map[string]any{{"name": "a.go", "contents": "package a"}, {"name": "b", "contents": ""}}},
		{`[]`, []map[string]any{}},
		{`not json`, nil},
		{``, nil},
		{`{"name":"x"}`, nil},
	}
	for _, tt := range tests {
		got := s.MultiPasteParts(&Paste{Content: Ptr(tt.content), Type: Ptr(PasteTypeMultiPaste)})
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("MultiPasteParts(%q) = %#v, want %#v", tt.content, got, tt.want)
		}
	}
}

func TestSavePasteIntegrations(t *testing.T) {
	s := newSQLiteStore(t)
	objects, search, cache := newFakeObjects(), &fakeSearch{}, newFakeCache()
	s.Objects, s.Search, s.Cache = objects, search, cache
	s.MinioThreshold = 10

	small := savePaste(t, s, func(p *Paste) { p.SetContent("short") })
	big := savePaste(t, s, func(p *Paste) { p.SetContent(strings.Repeat("é", 11)) })
	file := savePaste(t, s, func(p *Paste) { p.Type = Ptr(PasteTypeFile); p.SetContent(strings.Repeat("x", 50)) })

	waitFor(t, "search index updates", func() bool {
		return search.count("store:"+small.Key) == 1 && search.count("store:"+big.Key) == 1 && search.count("store:"+file.Key) == 1
	})
	waitFor(t, "S3 upload of the long paste", func() bool {
		p := s.PasteByKey(big.Key)
		return p.GetStorageType() == StorageS3 && p.RawContent() == `{"key":"`+big.Key+`"}`
	})
	if objects.count("store:"+small.Key) != 0 {
		t.Error("paste below MINIO_PASTESIZE_THRESHOLD uploaded to S3")
	}
	if objects.count("store:"+file.Key) != 0 {
		t.Error("FILE paste uploaded to S3")
	}
	if objects.stored[big.Key] != strings.Repeat("é", 11) {
		t.Errorf("S3 content %q", objects.stored[big.Key])
	}
	// The stored paste reads its content from S3
	if got := s.Content(s.PasteByKey(big.Key), false); got != strings.Repeat("é", 11) {
		t.Errorf("content via S3 = %q", got)
	}
	// Saving an existing paste clears its cached content
	reread := s.PasteByKey(small.Key)
	if err := s.SavePaste(reread); err != nil {
		t.Fatal(err)
	}
	if cache.count("delete:"+small.Key) != 1 {
		t.Errorf("cache not cleared on update")
	}
}

func TestDeletePaste(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		files := &fakeFiles{}
		s.Files = files
		victim := savePaste(t, s, func(p *Paste) { p.Type = Ptr(PasteTypeFile) })
		other := savePaste(t, s, nil)
		for _, p := range []*Paste{victim, other} {
			db := s.DB
			now := Now()
			must(t, db.Insert("paste_comments", &PasteComment{Paste: Ptr(p.Key), Content: Ptr("c"), CreatedAt: now, UpdatedAt: now}))
			must(t, db.Insert("paste_tags", &PasteTag{Paste: Ptr(p.Key), Tag: Ptr("t")}))
			must(t, db.Insert("public_paste_engagements", &PublicPasteEngagement{PasteID: Ptr(p.ID), Score: Ptr(1), CreatedAt: now, UpdatedAt: now}))
			must(t, db.Insert("paste_ai_info", &PasteAIInfo{PasteID: p.ID, Description: Ptr("d"), CreatedAt: now, UpdatedAt: now}))
			must(t, db.Insert("background_jobs", &BackgroundJob{Key: "job-" + p.Key, Type: Ptr(JobTypePasteAIInfo), EntityID: Ptr(p.ID), CreatedAt: now, UpdatedAt: now}))
			must(t, db.Insert("paste_files", &PasteFile{Paste: Ptr(p.Key), StoragePath: Ptr("files/xx/" + p.Key), CreatedAt: now, UpdatedAt: now}))
		}
		if s.AIInfo(victim) == nil || s.PasteFileFor(victim.Key) == nil {
			t.Fatal("AIInfo/PasteFileFor don't find the rows")
		}

		if err := s.DeletePaste(victim); err != nil {
			t.Fatal(err)
		}
		if s.PasteByKey(victim.Key) != nil {
			t.Error("paste still there")
		}
		counts := map[string]string{
			"paste_comments": "`paste` = ?", "paste_tags": "`paste` = ?", "paste_files": "`paste` = ?",
			"public_paste_engagements": "`paste_id` = ?", "paste_ai_info": "`paste_id` = ?", "background_jobs": "`entity_id` = ?",
		}
		for table, where := range counts {
			for _, p := range []*Paste{victim, other} {
				var arg any = p.Key
				if strings.Contains(where, "_id") {
					arg = p.ID
				}
				n := s.DB.Count("SELECT COUNT(*) FROM "+T(table)+" WHERE "+where, arg)
				if want := map[bool]int{true: 0, false: 1}[p == victim]; n != want {
					t.Errorf("%s rows for %s: %d, want %d", table, map[bool]string{true: "deleted paste", false: "other paste"}[p == victim], n, want)
				}
			}
		}
		if files.count("files/xx/"+victim.Key) != 1 || files.count("files/xx/"+other.Key) != 0 {
			t.Errorf("uploaded file deletes: %v", files.calls)
		}
		if s.AIInfo(victim) != nil || s.PasteFileFor(victim.Key) != nil {
			t.Error("AIInfo/PasteFileFor still find rows of the deleted paste")
		}
		// Deleting a paste that no longer exists is harmless
		if err := s.DeletePaste(victim); err != nil {
			t.Errorf("second delete: %v", err)
		}
	})
}

func TestDeletePasteIntegrations(t *testing.T) {
	s := newSQLiteStore(t)
	objects, search, cache := newFakeObjects(), &fakeSearch{}, newFakeCache()
	p := savePaste(t, s, nil)
	p.StorageType = Ptr(StorageS3)
	p.IndexedInElastic = Ptr(true)
	plain := savePaste(t, s, nil) // not in S3, not indexed
	s.Objects, s.Search, s.Cache = objects, search, cache
	// A FILE paste with no file row and no FileStore must not fail
	file := savePaste(t, s, func(p *Paste) { p.Type = Ptr(PasteTypeFile) })

	for _, x := range []*Paste{p, plain, file} {
		if err := s.DeletePaste(x); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "S3 and search deletes", func() bool {
		return objects.count("delete:"+p.Key) == 1 && search.count("delete:"+p.Key) == 1
	})
	if objects.count("delete:"+plain.Key) != 0 {
		t.Error("database-stored paste removed from S3")
	}
	// The search copy is removed even when the paste isn't marked indexed: a failed reindex leaves the flag false
	// while an old copy is still searchable
	waitFor(t, "search delete of the unindexed paste", func() bool { return search.count("delete:"+plain.Key) == 1 })
	if cache.count("delete:"+p.Key) != 1 || cache.count("delete:"+plain.Key) != 1 {
		t.Error("cache not cleared on delete")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeleteExpiredPastes(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		now := time.Now()
		east := time.FixedZone("UTC+14", 14*3600)  // wall clock far ahead of UTC
		west := time.FixedZone("UTC-11", -11*3600) // wall clock far behind UTC
		tests := []struct {
			name     string
			expireAt *time.Time
			deleted  bool
		}{
			{"no expiry", nil, false},
			{"expired a day ago", Ptr(now.Add(-24 * time.Hour)), true},
			{"expired a minute ago", Ptr(now.Add(-time.Minute)), true},
			{"expired a minute ago, written in UTC+14", Ptr(now.Add(-time.Minute).In(east)), true},
			{"expires in an hour", Ptr(now.Add(time.Hour)), false},
			{"expires in an hour, written in UTC-11", Ptr(now.Add(time.Hour).In(west)), false},
			{"expires in a year", Ptr(now.AddDate(1, 0, 0)), false},
		}
		pastes := make([]*Paste, len(tests))
		for i, tt := range tests {
			pastes[i] = savePaste(t, s, func(p *Paste) { p.ExpireAt = tt.expireAt })
			s.AddTag(pastes[i], "expiry")
		}
		s.DeleteExpiredPastes()
		for i, tt := range tests {
			gone := s.PasteByKey(pastes[i].Key) == nil
			if gone != tt.deleted {
				t.Errorf("%s: deleted=%v, want %v", tt.name, gone, tt.deleted)
			}
			if tt.deleted && len(s.Tags(pastes[i])) != 0 {
				t.Errorf("%s: tags left behind", tt.name)
			}
		}
		// Nothing more to do on a second run
		s.DeleteExpiredPastes()
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_pastes`"); n != 4 {
			t.Errorf("%d pastes left, want 4", n)
		}
	})
}

func TestStars(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		search := &fakeSearch{}
		s.Search = search
		u1, u2 := saveUser(t, s, UserTypeUser), saveUser(t, s, UserTypeUser)
		p := savePaste(t, s, nil)
		if s.HasStarred(u1, p) || s.StarCount(p) != 0 {
			t.Fatal("new paste starred")
		}
		// Each star raises the engagement in the background; wait in between so the two updates don't overlap
		// (concurrent AddInterest calls are covered by TestAddInterestConcurrent)
		s.Star(u1, p)
		waitFor(t, "engagement from the first star", func() bool { return s.EngagementScore(p) == 20 })
		s.Star(u1, p) // a second star by the same user is ignored
		s.Star(u2, p)
		if !s.HasStarred(u1, p) || !s.HasStarred(u2, p) || s.StarCount(p) != 2 {
			t.Errorf("after stars: count %d", s.StarCount(p))
		}
		waitFor(t, "engagement from two stars", func() bool { return s.EngagementScore(p) == 40 })
		waitFor(t, "search star updates", func() bool { return search.count("star:"+p.Key+":"+u1.ID) == 1 })

		s.Unstar(u1, p)
		if s.HasStarred(u1, p) || !s.HasStarred(u2, p) || s.StarCount(p) != 1 {
			t.Errorf("after unstar: count %d", s.StarCount(p))
		}
		waitFor(t, "engagement after unstar", func() bool { return s.EngagementScore(p) == 20 })
		waitFor(t, "search unstar", func() bool { return search.count("unstar:"+p.Key+":"+u1.ID) == 1 })
	})
}

func TestEngagement(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		search, ai := &fakeSearch{}, &fakeAI{}
		p := savePaste(t, s, nil)
		other := savePaste(t, s, nil)
		if s.EngagementScore(p) != 0 {
			t.Error("new paste has engagement")
		}
		s.AddInterest(p, 5)
		s.Search, s.AI = search, ai
		s.AddInterest(p, 7)
		s.AddInterest(p, -2)
		if got := s.EngagementScore(p); got != 10 {
			t.Errorf("score %d, want 10", got)
		}
		if s.EngagementScore(other) != 0 {
			t.Error("engagement leaked to another paste")
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_public_paste_engagements` WHERE `paste_id` = ?", p.ID); n != 1 {
			t.Errorf("%d engagement rows, want 1", n)
		}
		if search.count("engagement:"+p.Key) != 2 || ai.count("enqueue:"+p.Key) != 2 {
			t.Errorf("hooks: search %v ai %v", search.calls, ai.calls)
		}
		// A NULL score counts as 0
		s.DB.Exec("UPDATE `pastefy_public_paste_engagements` SET `score` = NULL WHERE `paste_id` = ?", p.ID)
		if s.EngagementScore(p) != 0 {
			t.Error("NULL score not 0")
		}
		s.AddInterest(p, 3)
		if s.EngagementScore(p) != 3 {
			t.Errorf("score after NULL + 3 = %d", s.EngagementScore(p))
		}
	})
}

// TestAddInterestConcurrent adds interest from many goroutines at once, as Star and Unstar do from the background
// workers. Every addition should count, and there should be one engagement row per paste.
func TestAddInterestConcurrent(t *testing.T) {
	s := newSQLiteStore(t)
	p := savePaste(t, s, nil)
	const n = 20
	done := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			s.AddInterest(p, 1)
		}()
	}
	for i := 0; i < n; i++ {
		<-done
	}
	rows := s.DB.Count("SELECT COUNT(*) FROM `pastefy_public_paste_engagements` WHERE `paste_id` = ?", p.ID)
	score := s.EngagementScore(p)
	if rows != 1 || score != n {
		t.Errorf("concurrent AddInterest: got %d engagement rows and score %d, want 1 row and score %d", rows, score, n)
	}
}

// TestS3ReadFailureKeepsText checks that saving an S3 paste without new text, while S3 can't be read, keeps the
// stored text: the failed read used to be uploaded as the paste's new, empty text.
func TestS3ReadFailureKeepsText(t *testing.T) {
	s := newSQLiteStore(t)
	objects := newFakeObjects()
	s.Objects, s.MinioThreshold = objects, 5
	p := savePaste(t, s, func(p *Paste) { p.SetContent("long enough text") })
	waitFor(t, "first upload", func() bool { return s.PasteByKey(p.Key).GetStorageType() == StorageS3 })

	objects.mu2.Lock()
	objects.fetchErr = errFake
	objects.mu2.Unlock()
	again := s.PasteByKey(p.Key)
	again.Title = Ptr("new title")
	must(t, s.SavePaste(again))
	waitFor(t, "the read attempt", func() bool { return objects.count("fetch:"+p.Key) >= 1 })
	time.Sleep(50 * time.Millisecond)

	if n := objects.count("store:" + p.Key); n != 1 {
		t.Errorf("uploaded %d times, want only the first upload", n)
	}
	objects.mu2.Lock()
	stored := objects.stored[p.Key]
	objects.mu2.Unlock()
	if stored != "long enough text" {
		t.Errorf("S3 text = %q", stored)
	}
	if row := s.PasteByKey(p.Key); row.GetStorageType() != StorageS3 || row.RawContent() != `{"key":"`+p.Key+`"}` {
		t.Errorf("row = %s %q", row.GetStorageType(), row.RawContent())
	}
	if _, err := s.ContentErr(s.PasteByKey(p.Key), false); err == nil {
		t.Error("ContentErr hid the failed read")
	}
}

// gatedObjects holds the upload of a chosen text until released, to make an older upload finish last.
type gatedObjects struct {
	*fakeObjects
	hold    string
	release chan struct{}
}

func (g *gatedObjects) Store(p *Paste, content string) (string, error) {
	if content == g.hold {
		<-g.release
	}
	return g.fakeObjects.Store(p, content)
}

// TestS3UploadsKeepNewestText checks that when an older upload finishes after a newer save, the paste keeps the
// newer text in S3 and in its row.
func TestS3UploadsKeepNewestText(t *testing.T) {
	s := newSQLiteStore(t)
	g := &gatedObjects{fakeObjects: newFakeObjects(), hold: "first long text", release: make(chan struct{})}
	s.Objects, s.MinioThreshold = g, 5
	p := savePaste(t, s, func(p *Paste) { p.SetContent("first long text") })
	time.Sleep(50 * time.Millisecond) // the first upload is now waiting
	second := s.PasteByKey(p.Key)
	second.SetContent("second long text")
	must(t, s.SavePaste(second))
	time.Sleep(50 * time.Millisecond)
	close(g.release)

	waitFor(t, "the newer upload", func() bool {
		row := s.PasteByKey(p.Key)
		return row.GetStorageType() == StorageS3 && g.count("store:"+p.Key) >= 1
	})
	time.Sleep(100 * time.Millisecond)
	g.mu2.Lock()
	stored := g.stored[p.Key]
	g.mu2.Unlock()
	if stored != "second long text" {
		t.Errorf("S3 text = %q, want the newer text", stored)
	}
	if got := s.Content(s.PasteByKey(p.Key), false); got != "second long text" {
		t.Errorf("paste text = %q, want the newer text", got)
	}
}
