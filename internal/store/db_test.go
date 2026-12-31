package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

func TestOpen(t *testing.T) {
	tests := []struct {
		name       string
		set        map[string]string
		wantDriver string
		wantErr    error
	}{
		{name: "no driver", set: nil, wantErr: ErrUnknownDriver},
		{name: "none", set: map[string]string{"database.driver": "none"}, wantErr: ErrUnknownDriver},
		{name: "postgres", set: map[string]string{"database.driver": "postgres"}, wantErr: ErrUnknownDriver},
		{name: "upper case not accepted", set: map[string]string{"database.driver": "SQLITE"}, wantErr: ErrUnknownDriver},
		// sql.Open doesn't connect, so the MySQL branch can be checked without a server
		{name: "mysql", set: map[string]string{"database.driver": "mysql", "database.host": "127.0.0.1", "database.port": "1",
			"database.pool.max": "7", "database.pool.min": "30"}, wantDriver: "mysql"},
		{name: "sqlite", set: map[string]string{"database.driver": "sqlite", "database.file": "TEMP"}, wantDriver: "sqlite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New()
			for k, v := range tt.set {
				if v == "TEMP" {
					v = filepath.Join(t.TempDir(), "x.sqlite")
				}
				cfg.Set(k, v)
			}
			db, err := Open(cfg)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Open err = %v, want %v", err, tt.wantErr)
				}
				if db != nil {
					t.Error("Open returned a DB with an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if db.Driver != tt.wantDriver {
				t.Errorf("Driver = %q, want %q", db.Driver, tt.wantDriver)
			}
			switch tt.wantDriver {
			case "mysql":
				if n := db.X.Stats().MaxOpenConnections; n != 7 {
					t.Errorf("MaxOpenConnections = %d, want database.pool.max 7", n)
				}
			case "sqlite":
				if n := db.X.Stats().MaxOpenConnections; n != 1 {
					t.Errorf("SQLite MaxOpenConnections = %d, want 1", n)
				}
				if err := db.Ping(context.Background()); err != nil {
					t.Errorf("Ping: %v", err)
				}
			}
		})
	}
}

// TestOpenSQLiteUnusualFileNames checks the file name is escaped in the DSN and the file lands at the literal path.
func TestOpenSQLiteUnusualFileNames(t *testing.T) {
	for _, name := range []string{"with space.sqlite", "hash#and?query.sqlite", "percent%20.sqlite", "ünï.sqlite"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			cfg := config.New()
			cfg.Set("database.driver", "sqlite")
			cfg.Set("database.file", path)
			db, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TABLE t (x INTEGER)"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("database file not at %q: %v", path, err)
			}
		})
	}
}

func TestOpenSQLitePragmas(t *testing.T) {
	db := openSQLite(t)
	var mode string
	if err := db.Get(&mode, "PRAGMA journal_mode"); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	var timeout int
	if err := db.Get(&timeout, "PRAGMA busy_timeout"); err != nil {
		t.Fatal(err)
	}
	if timeout != 10000 {
		t.Errorf("busy_timeout = %d, want 10000", timeout)
	}
}

func TestPingAfterClose(t *testing.T) {
	db, err := Open(sqliteConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(context.Background()); err == nil {
		t.Error("Ping succeeded on a closed pool")
	}
}

func TestArgConvertsTimesToUTCForSQLiteOnly(t *testing.T) {
	zone := time.FixedZone("UTC+5", 5*3600)
	local := time.Date(2026, 12, 30, 10, 0, 0, 0, zone)
	var nilTime *time.Time
	sqlite := &DB{Driver: "sqlite"}
	mysqlDB := &DB{Driver: "mysql"}

	tests := []struct {
		name string
		db   *DB
		in   any
		want any
	}{
		{"sqlite time", sqlite, local, local.UTC()},
		{"sqlite *time", sqlite, &local, local.UTC()},
		{"sqlite nil *time", sqlite, nilTime, nil},
		{"sqlite string", sqlite, "x", "x"},
		{"sqlite int", sqlite, 3, 3},
		{"mysql time unchanged", mysqlDB, local, local},
		{"mysql *time unchanged", mysqlDB, &local, &local},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.db.arg(tt.in)
			if gt, ok := got.(time.Time); ok {
				if gt.Location() != time.UTC && tt.db.Driver == "sqlite" {
					t.Errorf("location %v, want UTC", gt.Location())
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("arg(%v) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
	if got := sqlite.args([]any{local, "a"}); !reflect.DeepEqual(got, []any{local.UTC(), "a"}) {
		t.Errorf("args = %v", got)
	}
	if got := sqlite.args(nil); len(got) != 0 {
		t.Errorf("args(nil) = %v", got)
	}
}

func TestInsertUpdateGetSelect(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		db := s.DB
		// Auto-increment key zero: left out and filled in
		a := &PasteStar{Paste: Ptr("p1"), UserID: Ptr("u1")}
		b := &PasteStar{Paste: Ptr("p1"), UserID: Ptr("u2")}
		for _, x := range []*PasteStar{a, b} {
			if err := db.Insert("paste_stars", x); err != nil {
				t.Fatal(err)
			}
		}
		if a.ID == 0 || b.ID <= a.ID {
			t.Fatalf("auto ids not filled in: %d, %d", a.ID, b.ID)
		}
		// Auto-increment key set explicitly: kept
		c := &PasteStar{ID: 1000, Paste: Ptr("p2"), UserID: Ptr("u1")}
		if err := db.Insert("paste_stars", c); err != nil {
			t.Fatal(err)
		}
		var got PasteStar
		if err := db.Get(&got, "SELECT * FROM `pastefy_paste_stars` WHERE `id` = ?", 1000); err != nil {
			t.Fatal(err)
		}
		if Deref(got.Paste) != "p2" {
			t.Errorf("explicit id row = %+v", got)
		}
		// Update by primary key
		got.UserID = Ptr("u9")
		got.Paste = nil
		if err := db.Update("paste_stars", &got); err != nil {
			t.Fatal(err)
		}
		var again PasteStar
		if err := db.Get(&again, "SELECT "+Columns(PasteStar{})+" FROM "+T("paste_stars")+" WHERE `id` = ?", 1000); err != nil {
			t.Fatal(err)
		}
		if Deref(again.UserID) != "u9" || again.Paste != nil {
			t.Errorf("after Update: %+v", again)
		}
		// Select and Count
		var stars []PasteStar
		if err := db.Select(&stars, "SELECT * FROM `pastefy_paste_stars` WHERE `paste` = ? ORDER BY `id`", "p1"); err != nil {
			t.Fatal(err)
		}
		if len(stars) != 2 || Deref(stars[0].UserID) != "u1" || Deref(stars[1].UserID) != "u2" {
			t.Errorf("Select = %+v", stars)
		}
		if n := db.Count("SELECT COUNT(*) FROM `pastefy_paste_stars`"); n != 3 {
			t.Errorf("Count = %d, want 3", n)
		}
		if n := db.Count("SELECT COUNT(*) FROM `pastefy_no_such_table`"); n != 0 {
			t.Errorf("Count on an error = %d, want 0", n)
		}
		// Exec
		res, err := db.Exec("DELETE FROM `pastefy_paste_stars` WHERE `user_id` = ?", "u1")
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Errorf("RowsAffected = %d, want 1", n)
		}
		// Get with no row
		err = db.Get(&got, "SELECT * FROM `pastefy_paste_stars` WHERE `id` = ?", 424242)
		if !IsNotFound(err) {
			t.Errorf("Get on no row: %v, want sql.ErrNoRows", err)
		}
		// String primary keys (no auto-increment)
		tag := &TagListing{Tag: "go", PasteCount: Ptr(1)}
		if err := db.Insert("tag_listing", tag); err != nil {
			t.Fatal(err)
		}
		tag.PasteCount = Ptr(5)
		tag.DisplayName = Ptr("Go")
		if err := db.Update("tag_listing", tag); err != nil {
			t.Fatal(err)
		}
		var tl TagListing
		if err := db.Get(&tl, "SELECT * FROM `pastefy_tag_listing` WHERE `tag` = ?", "go"); err != nil {
			t.Fatal(err)
		}
		if Deref(tl.PasteCount) != 5 || Deref(tl.DisplayName) != "Go" {
			t.Errorf("tag after Update: %+v", tl)
		}
		if err := db.Insert("tag_listing", &TagListing{Tag: "go"}); err == nil {
			t.Error("duplicate primary key accepted")
		}
	})
}

func TestInsertAndUpdateErrors(t *testing.T) {
	db := newSQLiteStore(t).DB
	if err := db.Insert("no_such_table", &PasteStar{Paste: Ptr("x")}); err == nil {
		t.Error("Insert into a missing table succeeded")
	}
	type noPK struct {
		Name string `db:"name"`
	}
	if err := db.Update("paste_stars", &noPK{Name: "x"}); err == nil || !strings.Contains(err.Error(), "no primary key") {
		t.Errorf("Update without a primary key: %v", err)
	}
	if err := db.Update("no_such_table", &PasteStar{ID: 1}); err == nil {
		t.Error("Update of a missing table succeeded")
	}
	if err := db.Select(&[]PasteStar{}, "SELECT nonsense FROM"); err == nil {
		t.Error("Select of invalid SQL succeeded")
	}
}

type embeddedTimes struct {
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

type withEmbedded struct {
	ID int `db:"id,auto"`
	embeddedTimes
	Message  *string `db:"message"`
	Skipped  string  `db:"-"`
	Untagged string
	hidden   string `db:"hidden"`
}

func TestFieldsOfAndColumns(t *testing.T) {
	_ = withEmbedded{}.hidden
	fs := fieldsOf(reflect.TypeOf(withEmbedded{}))
	var names []string
	for _, f := range fs {
		names = append(names, f.column)
	}
	if got := strings.Join(names, ","); got != "id,created_at,updated_at,message" {
		t.Errorf("fieldsOf columns = %s", got)
	}
	if !fs[0].pk || !fs[0].auto {
		t.Errorf("id field = %+v, want pk and auto", fs[0])
	}
	if !reflect.DeepEqual(fs[1].index, []int{1, 0}) {
		t.Errorf("embedded field index = %v, want [1 0]", fs[1].index)
	}
	// Cached: the same slice comes back
	if again := fieldsOf(reflect.TypeOf(withEmbedded{})); &again[0] != &fs[0] {
		t.Error("fieldsOf result not cached")
	}

	tag := fieldsOf(reflect.TypeOf(TagListing{}))
	if !tag[0].pk || tag[0].auto {
		t.Errorf("TagListing.tag = %+v, want pk without auto", tag[0])
	}

	if got := Columns(&withEmbedded{}); got != "`id`,`created_at`,`updated_at`,`message`" {
		t.Errorf("Columns(pointer) = %s", got)
	}
	if Columns(withEmbedded{}) != Columns(&withEmbedded{}) {
		t.Error("Columns differs for value and pointer")
	}
	set := ColumnSet(&Paste{})
	for _, col := range []string{"id", "key", "visibility", "expire_at", "hash"} {
		if !set[col] {
			t.Errorf("ColumnSet(Paste) lacks %s", col)
		}
	}
	if set["cachedcontents"] || set["cachedContents"] || len(set) != 18 {
		t.Errorf("ColumnSet(Paste) = %v (want the 18 table columns)", sortedKeys(set))
	}
	if !reflect.DeepEqual(ColumnSet(PasteStar{}), ColumnSet(&PasteStar{})) {
		t.Error("ColumnSet differs for value and pointer")
	}
}

// TestModelsMatchSchema makes sure every model maps exactly onto its table's columns, so SELECT * scans work.
func TestModelsMatchSchema(t *testing.T) {
	models := map[string]any{
		"auth_keys": AuthKey{}, "background_jobs": BackgroundJob{}, "folder": Folder{}, "notification": Notification{},
		"password_reset_codes": PasswordResetCode{}, "paste_ai_info": PasteAIInfo{}, "paste_comments": PasteComment{},
		"paste_files": PasteFile{}, "paste_stars": PasteStar{}, "paste_tags": PasteTag{}, "pastes": Paste{},
		"public_paste_engagements": PublicPasteEngagement{}, "shared_pastes": SharedPaste{}, "tag_listing": TagListing{},
		"users": User{}, "elastic_pending_deletes": ElasticPendingDelete{},
	}
	if len(models) != len(schema) {
		t.Errorf("%d models for %d tables", len(models), len(schema))
	}
	for _, tb := range schema {
		m, ok := models[tb.name]
		if !ok {
			t.Errorf("no model for table %s", tb.name)
			continue
		}
		want := map[string]bool{}
		for _, col := range tb.columns {
			want[col.name] = true
		}
		got := ColumnSet(m)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: model columns %v, table columns %v", tb.name, sortedKeys(got), sortedKeys(want))
		}
		var pk string
		for _, f := range fieldsOf(reflect.TypeOf(m)) {
			if f.pk {
				pk = f.column
			}
		}
		if pk != tb.pk {
			t.Errorf("%s: model primary key %q, table primary key %q", tb.name, pk, tb.pk)
		}
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := T("pastes"); got != "`pastefy_pastes`" {
		t.Errorf("T = %s", got)
	}
	for n, want := range map[int]string{-1: "", 0: "", 1: "?", 3: "?,?,?"} {
		if got := Placeholders(n); got != want {
			t.Errorf("Placeholders(%d) = %q, want %q", n, got, want)
		}
	}
	if p := Ptr(42); *p != 42 {
		t.Errorf("Ptr = %v", *p)
	}
	if Deref[int](nil) != 0 || Deref[string](nil) != "" || Deref[*int](nil) != nil {
		t.Error("Deref(nil) not the zero value")
	}
	if Deref(Ptr("x")) != "x" {
		t.Error("Deref(Ptr(x)) != x")
	}
	if !IsNotFound(sql.ErrNoRows) || !IsNotFound(errors.Join(errFake, sql.ErrNoRows)) {
		t.Error("IsNotFound misses sql.ErrNoRows")
	}
	if IsNotFound(nil) || IsNotFound(errFake) {
		t.Error("IsNotFound true for another error")
	}
	if n := Now(); n.Nanosecond() != 0 || time.Since(n) > 2*time.Second || time.Since(n) < 0 {
		t.Errorf("Now() = %v, want the current time truncated to seconds", n)
	}
	if got := sortedKeys(map[string]bool{"b": true, "a": false, "c": true}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("sortedKeys = %v", got)
	}
}
