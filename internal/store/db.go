// Package store is Pastefy's database layer: the table layout (identical to the Java server's, so an existing
// database keeps working), the models, and the operations on them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
	"github.com/jmoiron/sqlx/reflectx"
	_ "modernc.org/sqlite"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

// TablePrefix is put in front of every table name, as in the Java server.
const TablePrefix = "pastefy_"

// DB wraps the connection pool.
type DB struct {
	X      *sqlx.DB
	Driver string // "mysql" or "sqlite"
}

// ErrUnknownDriver is returned when DATABASE_DRIVER isn't mysql or sqlite.
var ErrUnknownDriver = errors.New("unknown database driver")

// Open connects with the DATABASE_* settings.
func Open(cfg *config.Config) (*DB, error) {
	driver := cfg.Get("database.driver", "none")
	switch driver {
	case "mysql":
		mc := mysql.NewConfig()
		mc.User = cfg.Get("database.user", "root")
		mc.Passwd = cfg.Get("database.password", "")
		mc.Net = "tcp"
		mc.Addr = fmt.Sprintf("%s:%d", cfg.Get("database.host", "localhost"), cfg.Int("database.port", 3306))
		mc.DBName = cfg.Get("database.name", "app")
		mc.ParseTime = true
		// Times are stored as the server's wall-clock time, as the Java server's JDBC driver did
		mc.Loc = time.Local
		mc.Params = map[string]string{"charset": "utf8mb4"}
		mc.Collation = "utf8mb4_general_ci"
		x, err := sqlx.Open("mysql", mc.FormatDSN())
		if err != nil {
			return nil, err
		}
		x.SetMaxOpenConns(cfg.Int("database.pool.max", 50))
		x.SetMaxIdleConns(min(cfg.Int("database.pool.min", 20), cfg.Int("database.pool.max", 50)))
		x.SetConnMaxLifetime(30 * time.Minute)
		x.Mapper = reflectx.NewMapperFunc("db", strings.ToLower)
		return &DB{X: x, Driver: "mysql"}, nil
	case "sqlite":
		file := cfg.Get("database.file", "sb.sqlite")
		dsn := "file:" + (&url.URL{Path: file}).EscapedPath() + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_time_format=sqlite"
		x, err := sqlx.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
		x.SetMaxOpenConns(1)
		x.Mapper = reflectx.NewMapperFunc("db", strings.ToLower)
		return &DB{X: x, Driver: "sqlite"}, nil
	default:
		return nil, fmt.Errorf("%w %s", ErrUnknownDriver, driver)
	}
}

// T returns the quoted, prefixed table name.
func T(name string) string { return "`" + TablePrefix + name + "`" }

// arg converts query arguments: SQLite gets times in UTC so stored text sorts and compares correctly.
func (d *DB) arg(v any) any {
	if d.Driver != "sqlite" {
		return v
	}
	switch t := v.(type) {
	case time.Time:
		return t.UTC()
	case *time.Time:
		if t == nil {
			return nil
		}
		return t.UTC()
	}
	return v
}

func (d *DB) args(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = d.arg(a)
	}
	return out
}

// Exec runs a statement.
func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	return d.X.Exec(query, d.args(args)...)
}

// Select fills dest (a pointer to a slice) from a query.
func (d *DB) Select(dest any, query string, args ...any) error {
	return d.X.Select(dest, query, d.args(args)...)
}

// Get fills dest from the first row. It returns sql.ErrNoRows when there is none.
func (d *DB) Get(dest any, query string, args ...any) error {
	return d.X.Get(dest, query, d.args(args)...)
}

// Count runs a COUNT(*) query.
func (d *DB) Count(query string, args ...any) int {
	var n int
	if err := d.X.Get(&n, query, d.args(args)...); err != nil {
		return 0
	}
	return n
}

// Ping checks the connection.
func (d *DB) Ping(ctx context.Context) error { return d.X.PingContext(ctx) }

// Close closes the pool.
func (d *DB) Close() error { return d.X.Close() }

// field describes one mapped struct field.
type field struct {
	column string
	index  []int
	pk     bool
	auto   bool
}

var fieldCache sync.Map // reflect.Type -> []field

func fieldsOf(t reflect.Type) []field {
	if f, ok := fieldCache.Load(t); ok {
		return f.([]field)
	}
	var out []field
	var walk func(t reflect.Type, prefix []int)
	walk = func(t reflect.Type, prefix []int) {
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			idx := append(append([]int{}, prefix...), i)
			tag := sf.Tag.Get("db")
			if sf.Anonymous && tag == "" {
				walk(sf.Type, idx)
				continue
			}
			if tag == "" || tag == "-" || !sf.IsExported() {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			f := field{column: name, index: idx}
			for _, o := range strings.Split(opts, ",") {
				switch o {
				case "pk":
					f.pk = true
				case "auto":
					f.pk, f.auto = true, true
				}
			}
			out = append(out, f)
		}
	}
	walk(t, nil)
	fieldCache.Store(t, out)
	return out
}

// Insert writes a new row from a struct pointer. An auto-increment primary key that is zero is left out and filled
// in from the database afterwards.
func (d *DB) Insert(table string, obj any) error {
	v := reflect.ValueOf(obj).Elem()
	var cols, marks []string
	var vals []any
	var autoField *field
	for _, f := range fieldsOf(v.Type()) {
		fv := v.FieldByIndex(f.index)
		if f.auto && fv.IsZero() {
			ff := f
			autoField = &ff
			continue
		}
		cols = append(cols, "`"+f.column+"`")
		marks = append(marks, "?")
		vals = append(vals, d.arg(fv.Interface()))
	}
	res, err := d.X.Exec("INSERT INTO "+T(table)+" ("+strings.Join(cols, ",")+") VALUES ("+strings.Join(marks, ",")+")", vals...)
	if err != nil {
		return err
	}
	if autoField != nil {
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		fv := v.FieldByIndex(autoField.index)
		switch fv.Kind() {
		case reflect.Int, reflect.Int32, reflect.Int64:
			fv.SetInt(id)
		}
	}
	return nil
}

// Update writes every column of a struct pointer to the row with the same primary key.
func (d *DB) Update(table string, obj any) error {
	v := reflect.ValueOf(obj).Elem()
	var sets []string
	var vals []any
	var where string
	var pkVal any
	for _, f := range fieldsOf(v.Type()) {
		fv := v.FieldByIndex(f.index)
		if f.pk {
			where = "`" + f.column + "`=?"
			pkVal = fv.Interface()
			continue
		}
		sets = append(sets, "`"+f.column+"`=?")
		vals = append(vals, d.arg(fv.Interface()))
	}
	if where == "" {
		return errors.New("store: no primary key on " + table)
	}
	vals = append(vals, pkVal)
	_, err := d.X.Exec("UPDATE "+T(table)+" SET "+strings.Join(sets, ",")+" WHERE "+where, vals...)
	return err
}

// Columns returns the quoted column list of a model, for SELECT statements.
func Columns(obj any) string {
	t := reflect.TypeOf(obj)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fs := fieldsOf(t)
	cols := make([]string, len(fs))
	for i, f := range fs {
		cols[i] = "`" + f.column + "`"
	}
	return strings.Join(cols, ",")
}

// ColumnSet returns the column names of a model.
func ColumnSet(obj any) map[string]bool {
	t := reflect.TypeOf(obj)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	out := map[string]bool{}
	for _, f := range fieldsOf(t) {
		out[f.column] = true
	}
	return out
}

// IsNotFound reports whether err means "no row".
func IsNotFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// Placeholders returns "?,?,?" for n values.
func Placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }

// Deref returns *p, or the zero value when p is nil.
func Deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// Now is the current time truncated to seconds, as the database stores it.
func Now() time.Time { return time.Now().Truncate(time.Second) }

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
