package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Table describes a table for list queries: which API field names map to which columns and which columns a search
// looks in.
type Table struct {
	Name       string            // without prefix
	Fields     map[string]string // API field name (camelCase, as in the Java models) -> column
	Searchable []string          // columns searched with LIKE
	Bools      map[string]bool   // boolean columns
}

func camel(col string) string {
	parts := strings.Split(col, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

func newTable(name string, model any, searchable []string, aliases map[string]string) *Table {
	t := &Table{Name: name, Fields: map[string]string{}, Searchable: searchable, Bools: map[string]bool{}}
	for col := range ColumnSet(model) {
		t.Fields[camel(col)] = col
		t.Fields[col] = col
	}
	for alias, col := range aliases {
		t.Fields[alias] = col
	}
	for _, col := range sortedKeys(ColumnSet(model)) {
		for _, tc := range schemaFor(name) {
			if tc.name == col && strings.HasPrefix(tc.typ, "tinyint") {
				t.Bools[col] = true
			}
		}
	}
	return t
}

func schemaFor(name string) []column {
	for _, t := range schema {
		if t.name == name {
			return t.columns
		}
	}
	return nil
}

// Tables for list queries. Searchable columns are the Java models' @Searchable fields.
var (
	PastesTable  = newTable("pastes", Paste{}, []string{"folder", "created_at", "key", "title", "content", "type"}, nil)
	UsersTable   = newTable("users", User{}, []string{"name", "auth_provider", "type"}, map[string]string{"eMail": "email"})
	FoldersTable = newTable("folder", Folder{}, []string{"name", "parent", "created_at"}, nil)
	TagsTable    = newTable("tag_listing", TagListing{}, []string{"tag"}, nil)
)

// ErrUnknownField is returned for a filter or sort on a field the table doesn't have.
var ErrUnknownField = errors.New("unknown field")

// FieldHook lets a caller handle special filter fields (for example starredBy on pastes). It returns the SQL
// condition, its arguments and true when it handled the field.
type FieldHook func(field, op string, value string) (string, []any, bool)

// Query builds a SELECT on one table from conditions, list filters, a search and a sort.
type Query struct {
	t      *Table
	conds  []string
	args   []any
	orders []string
	Hook   FieldHook
}

// NewQuery starts a query on the table.
func (t *Table) NewQuery() *Query { return &Query{t: t} }

// Where adds an SQL condition (joined with AND).
func (q *Query) Where(cond string, args ...any) *Query {
	q.conds = append(q.conds, "("+cond+")")
	q.args = append(q.args, args...)
	return q
}

// Column returns the column for an API field name.
func (q *Query) Column(field string) (string, bool) {
	col, ok := q.t.Fields[field]
	return col, ok
}

// qualified returns the column with its table, so queries with joins stay unambiguous.
func (q *Query) qualified(col string) string { return "`" + TablePrefix + q.t.Name + "`.`" + col + "`" }

// Search adds a LIKE search over the table's searchable columns.
func (q *Query) Search(s string) *Query {
	if s == "" || len(q.t.Searchable) == 0 {
		return q
	}
	var ors []string
	for _, col := range q.t.Searchable {
		ors = append(ors, q.qualified(col)+" LIKE ?")
		q.args = append(q.args, "%"+s+"%")
	}
	q.conds = append(q.conds, "("+strings.Join(ors, " OR ")+")")
	return q
}

// Order adds a sort on an API field name.
func (q *Query) Order(field string, desc bool) error {
	col, ok := q.Column(field)
	if !ok {
		return fmt.Errorf("%w %s", ErrUnknownField, field)
	}
	dir := "ASC"
	if desc {
		dir = "DESC"
	}
	q.orders = append(q.orders, q.qualified(col)+" "+dir)
	return nil
}

// OrderRaw adds an ORDER BY expression.
func (q *Query) OrderRaw(expr string) { q.orders = append(q.orders, expr) }

// ApplyFilters adds list filters in the Java server's format: {"field": value}, {"field": {"$ne": value}},
// {"$and": [...]} and {"$or": [...]}, with the operators $eq, $ne, $null, $notNull, $gt, $gte, $lt and $lte.
// The whole object is one AND group.
func (q *Query) ApplyFilters(filters map[string]any) error {
	if len(filters) == 0 {
		return nil
	}
	cond, args, err := q.group(map[string]any{"$and": filters}, false)
	if err != nil {
		return err
	}
	if cond != "" {
		q.conds = append(q.conds, cond)
		q.args = append(q.args, args...)
	}
	return nil
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var numericKey = regexp.MustCompile(`^[0-9]+$`)

// arrayLike turns {"0": a, "1": b} (as query strings produce) into [a, b], like the Java helper. The values keep
// the order of their numbers, and the array is only as long as the number of values: a gap or a huge number such
// as filter[$or][99999999999] doesn't make a huge array (that crashed the server for anyone, signed in or not).
func arrayLike(v any) any {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return v
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if !numericKey.MatchString(k) {
			return v
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return numericLess(keys[i], keys[j]) })
	arr := make([]any, 0, len(keys))
	for _, k := range keys {
		arr = append(arr, m[k])
	}
	return arr
}

// numericLess compares two strings of digits by their value, however long they are.
func numericLess(a, b string) bool {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// group renders the conditions of one filter object; every condition in it is joined with OR when or is true,
// otherwise with AND (the Java server's rule).
func (q *Query) group(filters map[string]any, or bool) (string, []any, error) {
	var parts []string
	var args []any
	for _, key := range sortedMapKeys(filters) {
		value := filters[key]
		if key == "$and" || key == "$or" {
			value = arrayLike(value)
			arr, ok := value.([]any)
			if !ok {
				arr = []any{value}
			}
			childOr := key == "$or"
			var sub []string
			var subArgs []any
			for _, o := range arr {
				obj, ok := o.(map[string]any)
				if !ok {
					continue
				}
				c, a, err := q.group(obj, childOr)
				if err != nil {
					return "", nil, err
				}
				if c != "" {
					sub = append(sub, c)
					subArgs = append(subArgs, a...)
				}
			}
			if len(sub) > 0 {
				joiner := " AND "
				if childOr {
					joiner = " OR "
				}
				parts = append(parts, "("+strings.Join(sub, joiner)+")")
				args = append(args, subArgs...)
			}
			continue
		}
		ops, ok := value.(map[string]any)
		if !ok {
			ops = map[string]any{"$eq": value}
		}
		for _, op := range sortedMapKeys(ops) {
			c, a, err := q.fieldCond(key, op, ops[op])
			if err != nil {
				return "", nil, err
			}
			if c != "" {
				parts = append(parts, c)
				args = append(args, a...)
			}
		}
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	joiner := " AND "
	if or {
		joiner = " OR "
	}
	return "(" + strings.Join(parts, joiner) + ")", args, nil
}

func valueString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func (q *Query) fieldCond(field, op string, v any) (string, []any, error) {
	value := valueString(v)
	if q.Hook != nil {
		if c, a, ok := q.Hook(field, op, value); ok {
			return c, a, nil
		}
	}
	col, ok := q.Column(field)
	if !ok {
		return "", nil, fmt.Errorf("%w %s", ErrUnknownField, field)
	}
	var arg any = value
	if q.t.Bools[col] {
		arg = value == "true" || value == "1"
	}
	quoted := q.qualified(col)
	switch op {
	case "$eq":
		return quoted + " = ?", []any{arg}, nil
	case "$ne":
		return quoted + " != ?", []any{arg}, nil
	case "$null":
		return quoted + " IS NULL", nil, nil
	case "$notNull":
		return quoted + " IS NOT NULL", nil, nil
	case "$gt":
		return quoted + " > ?", []any{arg}, nil
	case "$gte":
		return quoted + " >= ?", []any{arg}, nil
	case "$lt":
		return quoted + " < ?", []any{arg}, nil
	case "$lte":
		return quoted + " <= ?", []any{arg}, nil
	}
	return "", nil, nil
}

// Clause returns " WHERE ... ORDER BY ..." for the query (empty parts left out) and its arguments.
func (q *Query) Clause() (string, []any) {
	s := ""
	if len(q.conds) > 0 {
		s += " WHERE " + strings.Join(q.conds, " AND ")
	}
	if len(q.orders) > 0 {
		s += " ORDER BY " + strings.Join(q.orders, ", ")
	}
	return s, append([]any{}, q.args...)
}

// WhereClause returns " WHERE ..." (without ORDER BY) and its arguments, for counts.
func (q *Query) WhereClause() (string, []any) {
	if len(q.conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(q.conds, " AND "), append([]any{}, q.args...)
}

// ListParams are the list query parameters: page (from 1), page_limit, search, sort and filters.
type ListParams struct {
	Page      int
	PageLimit int
	Search    string
	Sort      string // comma-separated fields; "+" before a field sorts ascending
	Filters   map[string]any
}

// PositiveInt reads a positive whole-number query parameter, as the Java server's RequestHelper.positiveInt: a
// missing or blank value gives fallback; anything else that isn't a whole number of at least 1 is an error whose
// message is meant for the client (the API answers it with 400).
func PositiveInt(values url.Values, name string, fallback int) (int, error) {
	raw := values.Get(name)
	if strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	// 32 bits, as Java's int: a larger number is refused like any other bad value
	n, err := strconv.ParseInt(strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' }), 10, 32)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("'%s' must be a whole number of at least 1", name)
	}
	return int(n), nil
}

// ParseListParams reads list parameters from a query string, as the Java server did: page (default 1), page_limit
// (default and maximum PASTEFY_PAGINATION_PAGE_LIMIT), search, sort, and either filters (a JSON object) or
// filter[field]=value pairs (an AND group). A page or page_limit that isn't a whole number of at least 1 is an error.
func ParseListParams(values url.Values, configLimit int, limitConfigured bool, defaultSort string) (ListParams, error) {
	p := ListParams{Page: 1, PageLimit: configLimit, Sort: defaultSort, Filters: map[string]any{}}
	var err error
	if p.Page, err = PositiveInt(values, "page", 1); err != nil {
		return p, err
	}
	if p.PageLimit, err = PositiveInt(values, "page_limit", configLimit); err != nil {
		return p, err
	}
	if limitConfigured && p.PageLimit > configLimit {
		p.PageLimit = configLimit
	}
	if p.PageLimit < 1 {
		p.PageLimit = 1
	}
	if values.Has("search") {
		p.Search = values.Get("search")
	}
	if values.Has("sort") {
		p.Sort = values.Get("sort")
	}
	if values.Has("filters") {
		var f map[string]any
		if err := json.Unmarshal([]byte(values.Get("filters")), &f); err != nil {
			return p, fmt.Errorf("filters: %w", err)
		}
		p.Filters = f
	} else if f := BracketParams(values, "filter"); len(f) > 0 {
		for k, v := range f {
			f[k] = arrayLike(v)
		}
		p.Filters = map[string]any{"$and": f}
	}
	return p, nil
}

// BracketParams turns filter[a]=1&filter[b][$ne]=2 into {"a":"1","b":{"$ne":"2"}}.
func BracketParams(values url.Values, name string) map[string]any {
	out := map[string]any{}
	for key, vals := range values {
		if !strings.HasPrefix(key, name+"[") || len(vals) == 0 {
			continue
		}
		rest := key[len(name):]
		var path []string
		for strings.HasPrefix(rest, "[") {
			end := strings.Index(rest, "]")
			if end < 0 {
				break
			}
			path = append(path, rest[1:end])
			rest = rest[end+1:]
		}
		if len(path) == 0 {
			continue
		}
		cur := out
		for i, seg := range path {
			if i == len(path)-1 {
				cur[seg] = vals[len(vals)-1]
				break
			}
			next, ok := cur[seg].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[seg] = next
			}
			cur = next
		}
	}
	return out
}

// ApplySort adds the sort parameter ("createdAt", "-x" isn't used; "+field" sorts ascending, otherwise descending).
func (q *Query) ApplySort(sortParam string) error {
	if sortParam == "" {
		return nil
	}
	for _, f := range strings.Split(sortParam, ",") {
		asc := strings.Contains(f, "+")
		field := strings.TrimSpace(strings.ReplaceAll(f, "+", ""))
		if field == "" {
			continue
		}
		if err := q.Order(field, !asc); err != nil {
			return err
		}
	}
	return nil
}

// ArrayLike is arrayLike for other packages.
func ArrayLike(v any) any { return arrayLike(v) }

// SortedKeys returns a map's keys in order.
func SortedKeys(m map[string]any) []string { return sortedMapKeys(m) }
