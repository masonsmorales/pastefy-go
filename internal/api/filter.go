package api

import (
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// filterSpec lists a table's filterable fields (the Java models' @Filterable fields): the field name as the Java
// model spells it, and its column.
type filterSpec struct {
	table  string
	fields map[string]string
}

// Filterable fields of the lists that take filter[key]=value parameters.
var (
	userFilters = filterSpec{table: "users", fields: map[string]string{
		"uniqueName": "unique_name", "eMail": "email", "authId": "auth_id", "authProvider": "auth_provider", "type": "type",
	}}
	folderFilters = filterSpec{table: "folder", fields: map[string]string{"userId": "user_id", "parent": "parent"}}
	tagFilters    = filterSpec{table: "tag_listing", fields: map[string]string{"tag": "tag"}}
)

// filterParams returns the filter[key]=value query parameters as key -> value (the last value when a key is
// repeated). Deeper keys such as filter[a][b] can't name a field and are left out.
func filterParams(values url.Values) map[string]string {
	out := map[string]string{}
	for key, vals := range values {
		if len(vals) == 0 || !strings.HasPrefix(key, "filter[") || !strings.HasSuffix(key, "]") {
			continue
		}
		name := key[len("filter[") : len(key)-1]
		if name == "" || strings.ContainsAny(name, "[]") {
			continue
		}
		out[name] = vals[len(vals)-1]
	}
	return out
}

// applyQueryFilter is the Java RequestHelper.queryFilter (the ORM's DefaultQueryFilter): each filter[key]=value
// whose key names a filterable field, as written in the Java model or in snake_case, adds "column = value"; the
// value "null" means IS NULL. Other keys are ignored, as before. None of these tables has a filterable boolean
// field, so values are always compared as text.
func applyQueryFilter(q *store.Query, spec filterSpec, values url.Values) {
	params := filterParams(values)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys) // a fixed order keeps the SQL the same for the same request
	for _, key := range keys {
		value := params[key]
		col, ok := spec.fields[key]
		if !ok {
			col, ok = spec.fields[toCamelCase(key)]
		}
		if !ok {
			continue
		}
		qualified := store.T(spec.table) + ".`" + col + "`"
		if value == "null" {
			q.Where(qualified + " IS NULL")
			continue
		}
		q.Where(qualified+" = ?", value)
	}
}

// toCamelCase is the Java ORM's Helper.toCamelCase: "-" and "_" start a new word, as does an upper-case letter after
// a lower-case one; every other letter is lower-cased ("unique_name" and "UNIQUE_NAME" -> "uniqueName").
func toCamelCase(s string) string {
	if s == "" {
		return s
	}
	src := []rune(s)
	var b strings.Builder
	b.WriteRune(unicode.ToLower(src[0]))
	word := false
	for i := 1; i < len(src); i++ {
		ch := src[i]
		if ch == '-' || ch == '_' {
			word = true
			continue
		}
		if unicode.IsUpper(ch) && unicode.IsLower(src[i-1]) {
			word = true
		}
		if word {
			b.WriteRune(unicode.ToUpper(ch))
		} else {
			b.WriteRune(unicode.ToLower(ch))
		}
		word = false
	}
	return b.String()
}

// userIDFilter is the Java RequestHelper.userIdPastesFilter: signed-out requests are refused unless
// PASTEFY_LIST_PASTES is true; users see only their own rows; admins see everyone's, or one user's with user_id.
func (h *handlers) userIDFilter(c *httpx.Ctx, q *store.Query, table string) error {
	u := c.User
	if u == nil && !h.a.Cfg.Bool("pastefy.listpastes", false) {
		return httpx.PermissionsDenied()
	}
	var filter *string
	if u != nil && !u.IsAdmin() {
		filter = &u.ID
	}
	if u.IsAdmin() && c.QueryHas("user_id") {
		v := c.Query("user_id")
		filter = &v
	}
	if filter != nil {
		q.Where(store.T(table)+".`user_id` = ?", *filter)
	}
	return nil
}
