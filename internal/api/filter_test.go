package api

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/store"
)

func TestToCamelCase(t *testing.T) {
	cases := map[string]string{
		"unique_name":  "uniqueName",
		"uniqueName":   "uniqueName",
		"UNIQUE_NAME":  "uniqueName",
		"e_mail":       "eMail",
		"eMail":        "eMail",
		"email":        "email",
		"TAG":          "tag",
		"auth-id":      "authId",
		"user_id":      "userId",
		"":             "",
		"a":            "a",
		"paste_count_": "pasteCount",
	}
	for in, want := range cases {
		if got := toCamelCase(in); got != want {
			t.Errorf("toCamelCase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterParams(t *testing.T) {
	v, _ := url.ParseQuery("filter[a]=1&filter[b]=x&filter[b]=y&filter[c][d]=2&filter=z&filterx[e]=3&filter[]=4&page=2")
	got := filterParams(v)
	want := map[string]string{"a": "1", "b": "y"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterParams = %v, want %v", got, want)
	}
}

func TestApplyQueryFilter(t *testing.T) {
	v, _ := url.ParseQuery("filter[unique_name]=bob&filter[TYPE]=ADMIN&filter[email]=ignored&filter[e_mail]=null&filter[name]=ignored")
	q := store.UsersTable.NewQuery()
	applyQueryFilter(q, userFilters, v)
	clause, args := q.Clause()
	wantClause := " WHERE (`pastefy_users`.`type` = ?) AND (`pastefy_users`.`email` IS NULL) AND (`pastefy_users`.`unique_name` = ?)"
	if clause != wantClause {
		t.Errorf("clause = %q\nwant      %q", clause, wantClause)
	}
	if !reflect.DeepEqual(args, []any{"ADMIN", "bob"}) {
		t.Errorf("args = %v", args)
	}

	q = store.TagsTable.NewQuery()
	applyQueryFilter(q, tagFilters, url.Values{"filter[paste_count]": {"1"}})
	if clause, _ := q.Clause(); clause != "" {
		t.Errorf("a field that isn't filterable must be ignored, got %q", clause)
	}

	q = store.FoldersTable.NewQuery()
	applyQueryFilter(q, folderFilters, url.Values{"filter[userId]": {"u1"}, "filter[parent]": {"null"}})
	if clause, _ := q.Clause(); !strings.Contains(clause, "`parent` IS NULL") || !strings.Contains(clause, "`user_id` = ?") {
		t.Errorf("folder clause = %q", clause)
	}
}
