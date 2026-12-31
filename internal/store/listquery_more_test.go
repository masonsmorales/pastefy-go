package store

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestCamel(t *testing.T) {
	for in, want := range map[string]string{"user_id": "userId", "key": "key", "indexed_in_elastic": "indexedInElastic", "a__b": "aB", "trailing_": "trailing"} {
		if got := camel(in); got != want {
			t.Errorf("camel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTables(t *testing.T) {
	if PastesTable.Fields["userId"] != "user_id" || PastesTable.Fields["user_id"] != "user_id" || PastesTable.Fields["expireAt"] != "expire_at" {
		t.Errorf("pastes fields %v", PastesTable.Fields)
	}
	if !PastesTable.Bools["encrypted"] || !PastesTable.Bools["indexed_in_elastic"] || PastesTable.Bools["title"] {
		t.Errorf("pastes bools %v", PastesTable.Bools)
	}
	if UsersTable.Fields["eMail"] != "email" {
		t.Errorf("users alias eMail missing: %v", UsersTable.Fields)
	}
	if schemaFor("no_such_table") != nil {
		t.Error("schemaFor of an unknown table not nil")
	}
}

func TestQueryOperators(t *testing.T) {
	tests := []struct {
		name    string
		filters map[string]any
		clause  string
		args    []any
	}{
		{"eq", map[string]any{"title": "x"}, "`pastefy_pastes`.`title` = ?", []any{"x"}},
		{"ne", map[string]any{"title": map[string]any{"$ne": "x"}}, "`pastefy_pastes`.`title` != ?", []any{"x"}},
		{"null", map[string]any{"folder": map[string]any{"$null": true}}, "`pastefy_pastes`.`folder` IS NULL", nil},
		{"notNull", map[string]any{"folder": map[string]any{"$notNull": ""}}, "`pastefy_pastes`.`folder` IS NOT NULL", nil},
		{"gt", map[string]any{"length": map[string]any{"$gt": float64(10)}}, "`pastefy_pastes`.`length` > ?", []any{"10"}},
		{"gte", map[string]any{"length": map[string]any{"$gte": json.Number("10")}}, "`pastefy_pastes`.`length` >= ?", []any{"10"}},
		{"lt", map[string]any{"length": map[string]any{"$lt": "5"}}, "`pastefy_pastes`.`length` < ?", []any{"5"}},
		{"lte", map[string]any{"length": map[string]any{"$lte": "5"}}, "`pastefy_pastes`.`length` <= ?", []any{"5"}},
		{"unknown operator ignored", map[string]any{"title": map[string]any{"$like": "x"}}, "", nil},
		{"bool true", map[string]any{"encrypted": true}, "`pastefy_pastes`.`encrypted` = ?", []any{true}},
		{"bool 1", map[string]any{"encrypted": "1"}, "`pastefy_pastes`.`encrypted` = ?", []any{true}},
		{"bool other", map[string]any{"encrypted": "yes"}, "`pastefy_pastes`.`encrypted` = ?", []any{false}},
		{"nil value", map[string]any{"title": nil}, "`pastefy_pastes`.`title` = ?", []any{""}},
		{"array value as JSON", map[string]any{"title": []any{"a"}}, "`pastefy_pastes`.`title` = ?", []any{`["a"]`}},
		{"nested and/or", map[string]any{"$or": []any{
			map[string]any{"$and": []any{map[string]any{"title": "a"}, map[string]any{"key": "b"}}},
			map[string]any{"title": "c"},
		}}, "((((`pastefy_pastes`.`title` = ?) AND (`pastefy_pastes`.`key` = ?))) OR (`pastefy_pastes`.`title` = ?))", []any{"a", "b", "c"}},
		{"array-like object", map[string]any{"$or": map[string]any{"1": map[string]any{"title": "b"}, "0": map[string]any{"title": "a"}}},
			"((`pastefy_pastes`.`title` = ?) OR (`pastefy_pastes`.`title` = ?))", []any{"a", "b"}},
		{"single object under $or", map[string]any{"$or": map[string]any{"title": "a"}}, "((`pastefy_pastes`.`title` = ?))", []any{"a"}},
		{"non-objects in $or skipped", map[string]any{"$or": []any{"junk", 3}}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := PastesTable.NewQuery()
			if err := q.ApplyFilters(tt.filters); err != nil {
				t.Fatal(err)
			}
			clause, args := q.WhereClause()
			if tt.clause == "" {
				if clause != "" {
					t.Errorf("clause %q, want none", clause)
				}
				return
			}
			if !strings.Contains(clause, tt.clause) {
				t.Errorf("clause %q, want it to contain %q", clause, tt.clause)
			}
			if len(args) != len(tt.args) || (len(args) > 0 && !reflect.DeepEqual(args, tt.args)) {
				t.Errorf("args %#v, want %#v", args, tt.args)
			}
		})
	}
}

func TestQueryUnknownFields(t *testing.T) {
	for _, f := range []map[string]any{
		{"password_hash` = 1 OR 1=1 --": "x"},
		{"$or": []any{map[string]any{"nope": "x"}}},
		{"title": map[string]any{"$ne": "x"}, "nope": map[string]any{"$ne": "y"}},
	} {
		if err := PastesTable.NewQuery().ApplyFilters(f); !errors.Is(err, ErrUnknownField) {
			t.Errorf("ApplyFilters(%v) = %v, want ErrUnknownField", f, err)
		}
	}
	if err := PastesTable.NewQuery().Order("nope", true); !errors.Is(err, ErrUnknownField) {
		t.Errorf("Order on an unknown field: %v", err)
	}
	if err := PastesTable.NewQuery().ApplySort("createdAt,`id`; DROP"); !errors.Is(err, ErrUnknownField) {
		t.Errorf("ApplySort with an unknown field: %v", err)
	}
	if err := PastesTable.NewQuery().ApplyFilters(nil); err != nil {
		t.Errorf("ApplyFilters(nil): %v", err)
	}
}

func TestQueryHook(t *testing.T) {
	q := PastesTable.NewQuery()
	q.Hook = func(field, op, value string) (string, []any, bool) {
		if field == "starredBy" {
			return "`id` IN (SELECT 1 WHERE ? = ?)", []any{op, value}, true
		}
		return "", nil, false
	}
	if err := q.ApplyFilters(map[string]any{"starredBy": "u1", "title": "t"}); err != nil {
		t.Fatal(err)
	}
	clause, args := q.Clause()
	if !strings.Contains(clause, "`id` IN (SELECT 1 WHERE ? = ?) AND `pastefy_pastes`.`title` = ?") {
		t.Errorf("clause %s", clause)
	}
	if !reflect.DeepEqual(args, []any{"$eq", "u1", "t"}) {
		t.Errorf("args %v", args)
	}
}

func TestQueryClauseBuilding(t *testing.T) {
	q := FoldersTable.NewQuery()
	if c, a := q.Clause(); c != "" || len(a) != 0 {
		t.Errorf("empty query clause %q %v", c, a)
	}
	if c, a := q.WhereClause(); c != "" || a != nil {
		t.Errorf("empty WhereClause %q %v", c, a)
	}
	q.Where("`user_id` = ?", "u1").Search("").Search("pro")
	q.OrderRaw("RAND()")
	must(t, q.ApplySort("+name, createdAt,,"))
	clause, args := q.Clause()
	want := " WHERE (`user_id` = ?) AND (`pastefy_folder`.`name` LIKE ? OR `pastefy_folder`.`parent` LIKE ? OR `pastefy_folder`.`created_at` LIKE ?)" +
		" ORDER BY RAND(), `pastefy_folder`.`name` ASC, `pastefy_folder`.`created_at` DESC"
	if clause != want {
		t.Errorf("clause\n%s\nwant\n%s", clause, want)
	}
	if !reflect.DeepEqual(args, []any{"u1", "%pro%", "%pro%", "%pro%"}) {
		t.Errorf("args %v", args)
	}
	where, wargs := q.WhereClause()
	if strings.Contains(where, "ORDER") || !reflect.DeepEqual(wargs, args) {
		t.Errorf("WhereClause %q %v", where, wargs)
	}
	// The returned args are a copy
	args[0] = "changed"
	if _, again := q.Clause(); again[0] != "u1" {
		t.Error("Clause args share the query's slice")
	}
	if col, ok := q.Column("userId"); !ok || col != "user_id" {
		t.Errorf("Column(userId) = %q %v", col, ok)
	}
	empty := &Table{Name: "x"}
	if c, _ := empty.NewQuery().Search("abc").Clause(); c != "" {
		t.Errorf("search on a table without searchable columns: %q", c)
	}
}

// TestQueryRunsOnSQLite runs built queries against a real database: the SQL is valid, values are bound (never
// spliced in), and the filters select the right rows.
func TestQueryRunsOnSQLite(t *testing.T) {
	s := newSQLiteStore(t)
	a := savePaste(t, s, func(p *Paste) { p.Title = Ptr("alpha"); p.UserID = Ptr("u1") })
	b := savePaste(t, s, func(p *Paste) { p.Title = Ptr("beta"); p.UserID = Ptr("u1"); p.Encrypted = Ptr(true) })
	savePaste(t, s, func(p *Paste) {
		p.Title = Ptr("x' OR '1'='1")
		p.UserID = Ptr("u2")
		p.Visibility = Ptr(VisibilityPrivate)
	})

	run := func(filters map[string]any, search, sort string) []string {
		t.Helper()
		q := PastesTable.NewQuery()
		must(t, q.ApplyFilters(filters))
		q.Search(search)
		must(t, q.ApplySort(sort))
		clause, args := q.Clause()
		var titles []string
		for _, p := range s.Pastes(clause, args...) {
			titles = append(titles, Deref(p.Title))
		}
		return titles
	}
	tests := []struct {
		name    string
		filters map[string]any
		search  string
		sort    string
		want    []string
	}{
		{"by user, title ascending", map[string]any{"userId": "u1"}, "", "+title", []string{"alpha", "beta"}},
		{"by user, title descending", map[string]any{"userId": "u1"}, "", "title", []string{"beta", "alpha"}},
		{"encrypted bool", map[string]any{"encrypted": "true"}, "", "", []string{"beta"}},
		{"not encrypted", map[string]any{"encrypted": false, "userId": "u1"}, "", "", []string{"alpha"}},
		{"injection attempt is just a value", map[string]any{"title": "x' OR '1'='1"}, "", "", []string{"x' OR '1'='1"}},
		{"or", map[string]any{"$or": []any{map[string]any{"title": "alpha"}, map[string]any{"visibility": VisibilityPrivate}}}, "", "+id", []string{"alpha", "x' OR '1'='1"}},
		{"search", nil, "lph", "", []string{"alpha"}},
		{"search with wildcard characters", nil, "' OR", "", []string{"x' OR '1'='1"}},
		{"no match", map[string]any{"key": a.Key, "title": "beta"}, "", "", nil},
		{"key", map[string]any{"key": b.Key}, "", "", []string{"beta"}},
	}
	for _, tt := range tests {
		if got := run(tt.filters, tt.search, tt.sort); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestArrayLikeAndValueString(t *testing.T) {
	tests := []struct {
		in, want any
	}{
		{map[string]any{"0": "a", "1": "b"}, []any{"a", "b"}},
		{map[string]any{"2": "c"}, []any{"c"}},
		{map[string]any{"10": "b", "9": "a", "011": "c"}, []any{"a", "b", "c"}},
		// A huge index once made a huge array and crashed the server
		{map[string]any{"99999999999999999999": "x"}, []any{"x"}},
		{map[string]any{"9223372036854775807": "x", "1": "y"}, []any{"y", "x"}},
		{map[string]any{"0": "a", "x": "b"}, map[string]any{"0": "a", "x": "b"}},
		{map[string]any{}, map[string]any{}},
		{"plain", "plain"},
	}
	for _, tt := range tests {
		if got := arrayLike(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("arrayLike(%v) = %#v, want %#v", tt.in, got, tt.want)
		}
	}
	for in, want := range map[any]string{nil: "", "s": "s", true: "true", false: "false", 1.5: "1.5", float64(3): "3", json.Number("7"): "7", 4: "4"} {
		if got := valueString(in); got != want {
			t.Errorf("valueString(%#v) = %q, want %q", in, got, want)
		}
	}
}

func TestBracketParams(t *testing.T) {
	v, _ := url.ParseQuery("filter[a]=1&filter[b][$ne]=2&filter[b][$gt]=0&filter[c]=x&filter[c]=last&other[z]=9&filter=bare&filter[]=empty&filter[d=broken&filterx[e]=no")
	got := BracketParams(v, "filter")
	want := map[string]any{
		"a": "1",
		"b": map[string]any{"$ne": "2", "$gt": "0"},
		"c": "last",
		"":  "empty",
	}
	if _, ok := got["d=broken"]; ok {
		t.Errorf("unclosed bracket accepted: %v", got)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BracketParams = %#v, want %#v", got, want)
	}
	v, _ = url.ParseQuery("f[a][b]=1")
	if got := BracketParams(v, "f"); !reflect.DeepEqual(got, map[string]any{"a": map[string]any{"b": "1"}}) {
		t.Errorf("nested = %#v", got)
	}
}

func TestParseListParamsEdgeCases(t *testing.T) {
	tests := []struct {
		query     string
		limit     int
		limited   bool
		wantPage  int
		wantLimit int
		wantErr   bool
	}{
		{"", 50, true, 1, 50, false},
		{"page=&page_limit=", 50, true, 1, 50, false},
		{"page=+2&page_limit=" + url.QueryEscape(" 7 "), 50, true, 2, 7, false},
		{"page=0", 50, true, 0, 0, true},
		{"page_limit=0", 50, true, 0, 0, true},
		{"page=-3", 50, false, 0, 0, true},
		{"page_limit=-1", 50, false, 0, 0, true},
		{"page_limit=500", 50, false, 1, 500, false}, // not configured: no maximum
		{"page_limit=500", 50, true, 1, 50, false},
		{"page=x", 50, true, 0, 0, true},
		{"page_limit=1.5", 50, true, 0, 0, true},
		{"filters={broken", 50, true, 0, 0, true},
	}
	for _, tt := range tests {
		v, _ := url.ParseQuery(tt.query)
		p, err := ParseListParams(v, tt.limit, tt.limited, "createdAt")
		if tt.wantErr {
			if err == nil {
				t.Errorf("%q: no error", tt.query)
			}
			continue
		}
		if err != nil || p.Page != tt.wantPage || p.PageLimit != tt.wantLimit {
			t.Errorf("%q: page %d limit %d err %v; want %d %d", tt.query, p.Page, p.PageLimit, err, tt.wantPage, tt.wantLimit)
		}
		if p.Sort != "createdAt" || p.Search != "" {
			t.Errorf("%q: sort %q search %q", tt.query, p.Sort, p.Search)
		}
	}
	v, _ := url.ParseQuery("search=&sort=&filter[$or][0][title]=a&filter[$or][1][title]=b")
	p, err := ParseListParams(v, 50, true, "createdAt")
	if err != nil {
		t.Fatal(err)
	}
	if p.Sort != "" || p.Search != "" {
		t.Errorf("explicit empty sort/search not kept: %+v", p)
	}
	and := p.Filters["$and"].(map[string]any)
	if or, ok := and["$or"].([]any); !ok || len(or) != 2 {
		t.Errorf("bracket $or not turned into an array: %#v", and)
	}
	q := PastesTable.NewQuery()
	must(t, q.ApplyFilters(p.Filters))
	if c, args := q.WhereClause(); !strings.Contains(c, " OR ") || len(args) != 2 {
		t.Errorf("filters from brackets: %s %v", c, args)
	}
}
