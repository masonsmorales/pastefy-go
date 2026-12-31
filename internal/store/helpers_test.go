package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
	"github.com/jmoiron/sqlx/reflectx"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

// sqliteConfig returns settings for a fresh SQLite file in a temporary directory.
func sqliteConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.New()
	cfg.Set("database.driver", "sqlite")
	cfg.Set("database.file", filepath.Join(t.TempDir(), "test.sqlite"))
	return cfg
}

// openSQLite opens (without migrating) a fresh SQLite database that is closed when the test ends.
func openSQLite(t *testing.T) *DB {
	t.Helper()
	db, err := Open(sqliteConfig(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// newSQLiteStore returns a store on a fresh, migrated SQLite database.
func newSQLiteStore(t *testing.T) *Store {
	t.Helper()
	db := openSQLite(t)
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return New(db)
}

// mysqlEnabled reports whether the MariaDB/MySQL variants should run (PASTEFY_TEST_MYSQL set).
func mysqlEnabled() bool { return os.Getenv("PASTEFY_TEST_MYSQL") != "" }

func mysqlSocket() string {
	if s := os.Getenv("PASTEFY_TEST_MYSQL_SOCKET"); s != "" {
		return s
	}
	return "/run/mysqld/mysqld.sock"
}

// openMySQL creates a uniquely named database (root over the local socket), drops it when the test ends and
// returns a connection to it configured like Open's MySQL branch (server-local times, utf8mb4).
func openMySQL(t *testing.T) *DB {
	t.Helper()
	if !mysqlEnabled() {
		t.Skip("set PASTEFY_TEST_MYSQL=1 to run the MariaDB/MySQL variants")
	}
	root, err := sql.Open("mysql", "root@unix("+mysqlSocket()+")/")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := "pastefy_store_test_" + strings.ToLower(RandomString(10))
	if _, err := root.Exec("CREATE DATABASE `" + name + "` DEFAULT CHARSET utf8mb4"); err != nil {
		t.Fatalf("create database (is MariaDB running on %s?): %v", mysqlSocket(), err)
	}
	t.Cleanup(func() {
		r, err := sql.Open("mysql", "root@unix("+mysqlSocket()+")/")
		if err != nil {
			return
		}
		defer r.Close()
		r.Exec("DROP DATABASE IF EXISTS `" + name + "`")
	})
	mc := mysql.NewConfig()
	mc.User = "root"
	mc.Net = "unix"
	mc.Addr = mysqlSocket()
	mc.DBName = name
	mc.ParseTime = true
	mc.Loc = time.Local
	mc.Params = map[string]string{"charset": "utf8mb4"}
	mc.Collation = "utf8mb4_general_ci"
	x, err := sqlx.Open("mysql", mc.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	x.Mapper = reflectx.NewMapperFunc("db", strings.ToLower)
	db := &DB{X: x, Driver: "mysql"}
	t.Cleanup(func() { db.Close() })
	return db
}

// forEachBackend runs f on a fresh migrated store for SQLite and, when enabled, for MariaDB/MySQL.
func forEachBackend(t *testing.T, f func(t *testing.T, s *Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { f(t, newSQLiteStore(t)) })
	t.Run("mysql", func(t *testing.T) {
		db := openMySQL(t)
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		f(t, New(db))
	})
}

// waitFor polls cond until it is true, failing the test after five seconds. Used for work done by Store.Async.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// savePaste stores a new paste with the given fields set.
func savePaste(t *testing.T, s *Store, mod func(p *Paste)) *Paste {
	t.Helper()
	p := NewPaste()
	p.SetContent("content of " + p.Key)
	if mod != nil {
		mod(p)
	}
	if err := s.SavePaste(p); err != nil {
		t.Fatalf("SavePaste: %v", err)
	}
	return p
}

// saveUser stores a new user of the given type.
func saveUser(t *testing.T, s *Store, userType string) *User {
	t.Helper()
	u := s.NewUser()
	u.Type = Ptr(userType)
	u.Name = Ptr("user " + u.ID)
	u.UniqueName = Ptr(strings.ToLower(u.ID))
	if err := s.SaveUser(u); err != nil {
		t.Fatalf("SaveUser: %v", err)
	}
	return u
}

// ---- fakes for the optional integrations; all are safe for use from the background workers ----

type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *recorder) count(call string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c == call {
			n++
		}
	}
	return n
}

type fakeCache struct {
	recorder
	access   map[string]int64
	contents map[string]string
}

func newFakeCache() *fakeCache {
	return &fakeCache{access: map[string]int64{}, contents: map[string]string{}}
}

func (c *fakeCache) IncreaseAccessCount(p *Paste) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.access[p.Key]++
}

func (c *fakeCache) AccessCount(p *Paste) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.access[p.Key]
}

func (c *fakeCache) SetContent(p *Paste, content string) {
	c.add("set:" + p.Key)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.contents[p.Key] = content
}

func (c *fakeCache) Content(p *Paste) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.contents[p.Key]
	return v, ok
}

func (c *fakeCache) Delete(p *Paste) {
	c.add("delete:" + p.Key)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.contents, p.Key)
}

type fakeObjects struct {
	recorder
	mu2      sync.Mutex
	stored   map[string]string
	fetchErr error
}

func newFakeObjects() *fakeObjects { return &fakeObjects{stored: map[string]string{}} }

func (o *fakeObjects) Store(p *Paste, content string) (string, error) {
	o.add("store:" + p.Key)
	o.mu2.Lock()
	defer o.mu2.Unlock()
	o.stored[p.Key] = content
	return `{"key":"` + p.Key + `"}`, nil
}

func (o *fakeObjects) Fetch(p *Paste) (string, error) {
	o.add("fetch:" + p.Key)
	o.mu2.Lock()
	defer o.mu2.Unlock()
	if o.fetchErr != nil {
		return "", o.fetchErr
	}
	return o.stored[p.Key], nil
}

func (o *fakeObjects) Delete(p *Paste) error {
	o.add("delete:" + p.Key)
	return nil
}

type fakeSearch struct{ recorder }

func (f *fakeSearch) StorePaste(p *Paste)       { f.add("store:" + p.Key) }
func (f *fakeSearch) DeletePaste(p *Paste)      { f.add("delete:" + p.Key) }
func (f *fakeSearch) UpdateTags(p *Paste)       { f.add("tags:" + p.Key) }
func (f *fakeSearch) UpdateEngagement(p *Paste) { f.add("engagement:" + p.Key) }
func (f *fakeSearch) AddStar(p *Paste, u *User) { f.add("star:" + p.Key + ":" + u.ID) }
func (f *fakeSearch) RemoveStar(p *Paste, u *User) {
	f.add("unstar:" + p.Key + ":" + u.ID)
}

type fakeFiles struct{ recorder }

func (f *fakeFiles) Delete(relative string) { f.add(relative) }

type fakeAI struct {
	recorder
	desc string
	err  error
}

func (a *fakeAI) GenerateTagDescription(t *TagListing) (string, error) {
	a.add("describe:" + t.Tag)
	return a.desc, a.err
}

func (a *fakeAI) EnqueueIfEligible(p *Paste) { a.add("enqueue:" + p.Key) }

var errFake = errors.New("fake failure")
