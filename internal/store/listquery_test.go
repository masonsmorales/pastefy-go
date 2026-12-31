package store

import (
	"net/url"
	"strings"
	"testing"
)

func TestApplyFilters(t *testing.T) {
	q := PastesTable.NewQuery()
	err := q.ApplyFilters(map[string]any{
		"visibility": "PUBLIC",
		"$or":        []any{map[string]any{"userId": "u1"}, map[string]any{"title": map[string]any{"$ne": "x"}}},
		"encrypted":  "false",
	})
	if err != nil {
		t.Fatal(err)
	}
	clause, args := q.Clause()
	// The $or objects are joined with OR; everything else at the top level with AND
	if !strings.Contains(clause, "((`pastefy_pastes`.`user_id` = ?) OR (`pastefy_pastes`.`title` != ?)) AND `pastefy_pastes`.`encrypted` = ? AND `pastefy_pastes`.`visibility` = ?") {
		t.Errorf("clause %s", clause)
	}
	if len(args) != 4 {
		t.Errorf("args %v", args)
	}
	if err := PastesTable.NewQuery().ApplyFilters(map[string]any{"nope; DROP": "x"}); err == nil {
		t.Error("unknown field accepted")
	}
	if err := PastesTable.NewQuery().ApplySort("createdAt,+title"); err != nil {
		t.Error(err)
	}
}

func TestParseListParams(t *testing.T) {
	v, _ := url.ParseQuery("page=2&page_limit=500&filter[visibility]=PUBLIC&sort=createdAt")
	p, err := ParseListParams(v, 50, true, "createdAt")
	if err != nil || p.Page != 2 || p.PageLimit != 50 {
		t.Fatalf("%+v %v", p, err)
	}
	and, ok := p.Filters["$and"].(map[string]any)
	if !ok || and["visibility"] != "PUBLIC" {
		t.Errorf("filters %v", p.Filters)
	}
	v, _ = url.ParseQuery(`filters={"$or":[{"userId":"a"}]}`)
	p, _ = ParseListParams(v, 50, false, "")
	if _, ok := p.Filters["$or"]; !ok {
		t.Errorf("json filters %v", p.Filters)
	}
}
