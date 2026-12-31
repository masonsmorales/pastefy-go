package elastic

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

// SearchFields are the fields a search looks in; matches in the title count three times.
var SearchFields = []string{"title^3", "content", "user.name", "user.uniqueName"}

// dateFields are filtered with epoch milliseconds in the index.
var dateFields = map[string]bool{"createdAt": true, "updatedAt": true, "expireAt": true}

// Searcher runs paste lists on Elasticsearch (pastes.Searcher).
type Searcher struct {
	App *app.App
	C   *Client
}

// boolQuery collects the clauses of an Elasticsearch bool query.
type boolQuery struct {
	must, should, mustNot, filter []any
	minimumShouldMatch            string
}

func (b *boolQuery) json() map[string]any {
	m := map[string]any{}
	if len(b.filter) > 0 {
		m["filter"] = b.filter
	}
	if b.minimumShouldMatch != "" {
		m["minimum_should_match"] = b.minimumShouldMatch
	}
	if len(b.must) > 0 {
		m["must"] = b.must
	}
	if len(b.mustNot) > 0 {
		m["must_not"] = b.mustNot
	}
	if len(b.should) > 0 {
		m["should"] = b.should
	}
	return map[string]any{"bool": m}
}

var numericKey = regexp.MustCompile(`^[0-9]+$`)

// asList turns a filter group into a list: arrays stay, objects with only numeric keys (filter[$or][0][...]) become
// arrays, anything else becomes a one-element list.
func asList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		if len(x) > 0 {
			keys := make([]int, 0, len(x))
			for k := range x {
				if !numericKey.MatchString(k) {
					return []any{v}
				}
				n, _ := strconv.Atoi(k)
				keys = append(keys, n)
			}
			sort.Ints(keys)
			out := make([]any, 0, len(keys))
			for _, k := range keys {
				out = append(out, x[strconv.Itoa(k)])
			}
			return out
		}
	}
	return []any{v}
}

// valueString renders a filter value the way the Java AbstractElement.string() did.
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
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return x.String()
	case fmt.Stringer:
		return x.String()
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// rangeValue converts a date written as text ("2026-12-26 10:00:00" or ISO-8601) to epoch milliseconds, the form
// the Java server used for date filters when Elasticsearch was on (ListQueryParameters.fromDate).
func rangeValue(field, value string) string {
	if !dateFields[field] {
		return value
	}
	if _, err := strconv.ParseInt(value, 10, 64); err == nil {
		return value
	}
	if t, ok := timefmt.Parse(value); ok {
		return strconv.FormatInt(t.UnixMilli(), 10)
	}
	return value
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// buildBool adds a filter object's conditions to b ($and groups as must, $or groups as should with at least one
// match, field conditions with $eq/$ne/$null/$notNull/$gt/$gte/$lt/$lte).
func buildBool(filters map[string]any, b *boolQuery) error {
	for _, key := range sortedKeys(filters) {
		value := filters[key]
		if key == "$and" || key == "$or" {
			for _, o := range asList(value) {
				obj, ok := o.(map[string]any)
				if !ok {
					return httpx.Validation("filter groups must contain objects")
				}
				inner := &boolQuery{}
				if err := buildBool(obj, inner); err != nil {
					return err
				}
				if key == "$and" {
					b.must = append(b.must, inner.json())
				} else {
					b.should = append(b.should, inner.json())
					b.minimumShouldMatch = "1"
				}
			}
			continue
		}
		ops, ok := value.(map[string]any)
		if !ok {
			ops = map[string]any{"$eq": value}
		}
		for _, op := range sortedKeys(ops) {
			v := valueString(ops[op])
			term := map[string]any{"term": map[string]any{key: map[string]any{"value": v}}}
			exists := map[string]any{"exists": map[string]any{"field": key}}
			switch op {
			case "$eq":
				b.must = append(b.must, term)
			case "$ne":
				b.mustNot = append(b.mustNot, term)
			case "$null":
				b.mustNot = append(b.mustNot, exists)
			case "$notNull":
				b.must = append(b.must, exists)
			case "$gt", "$gte", "$lt", "$lte":
				b.must = append(b.must, map[string]any{"range": map[string]any{key: map[string]any{op[1:]: rangeValue(key, v)}}})
			}
		}
	}
	return nil
}

// BuildSearch returns the body of the _search request for a paste list.
func BuildSearch(p *pastes.ListParams) (map[string]any, error) {
	q := &boolQuery{}
	if len(p.FilterTags) > 0 {
		q.must = append(q.must, map[string]any{"terms": map[string]any{"tags": p.FilterTags}})
	}
	if strings.TrimSpace(p.Search) != "" {
		q.must = append(q.must, map[string]any{"multi_match": map[string]any{
			"query":                p.Search,
			"fields":               SearchFields,
			"fuzziness":            "2",
			"prefix_length":        0,
			"max_expansions":       30,
			"minimum_should_match": "1",
		}})
	}
	if len(p.Filters) > 0 {
		inner := &boolQuery{}
		if err := buildBool(map[string]any{"$and": p.Filters}, inner); err != nil {
			return nil, err
		}
		q.filter = append(q.filter, inner.json())
	}
	body := map[string]any{
		"query": q.json(),
		"size":  p.PageLimit,
		"from":  p.PageLimit * (p.Page - 1),
	}
	if p.Sort != "" {
		var sorts []any
		for _, f := range strings.Split(p.Sort, ",") {
			// "+" before a field sorts ascending
			asc := strings.Contains(f, "+")
			field := strings.TrimSpace(strings.ReplaceAll(f, "+", ""))
			if field == "" {
				continue
			}
			order := "desc"
			if asc {
				order = "asc"
			}
			sorts = append(sorts, map[string]any{field: map[string]any{"order": order}})
		}
		if len(sorts) > 0 {
			body["sort"] = sorts
		}
	}
	return body, nil
}

// SearchPastes runs a paste list on the index.
func (s *Searcher) SearchPastes(c *httpx.Ctx, p *pastes.ListParams) ([]*resp.Paste, error) {
	body, err := BuildSearch(p)
	if err != nil {
		return nil, err
	}
	docs, err := s.C.Search(body)
	if err != nil {
		return nil, err
	}
	out := make([]*resp.Paste, 0, len(docs))
	for _, d := range docs {
		r := DocResponse(s.App, d)
		if p.ShortenContent {
			r.ShortenContent()
		}
		out = append(out, r)
	}
	return out, nil
}

// Search runs a _search on the pastes index and returns the documents found.
func (c *Client) Search(body map[string]any) ([]*Doc, error) {
	ctx, cancel := timeout()
	defer cancel()
	es := c.es
	raw, err := do(es.Search(es.Search.WithContext(ctx), es.Search.WithIndex(PastesIndex), es.Search.WithBody(jsonBody(body))))
	if err != nil {
		return nil, err
	}
	var r struct {
		Hits struct {
			Hits []struct {
				Source *Doc `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("reading the search answer: %w", err)
	}
	docs := make([]*Doc, 0, len(r.Hits.Hits))
	for _, h := range r.Hits.Hits {
		if h.Source != nil {
			docs = append(docs, h.Source)
		}
	}
	return docs, nil
}

// DocResponse builds the list entry for an index document. Like the Java server it has no tags and no "starred"
// flag, since those aren't read from the database here.
// forked_from is given only when the original is Public, as for a signed-out visitor.
func DocResponse(a *app.App, d *Doc) *resp.Paste {
	r := &resp.Paste{
		FromIndex:  true,
		Exists:     true,
		Title:      d.Title,
		Content:    d.Content,
		Encrypted:  d.Encrypted,
		Folder:     d.Folder,
		UserID:     d.UserID,
		Visibility: d.Visibility,
		ForkedFrom: resp.VisibleOriginal(a, d.ForkedFrom, nil),
		Type:       d.Type,
	}
	if d.Key != nil {
		r.ID = *d.Key
	}
	r.RawURL = a.Cfg.ServerName() + "/" + r.ID + "/raw"
	if d.CreatedAt != nil {
		r.CreatedAt = timefmt.ISOPtr(&d.CreatedAt.Time)
	}
	if d.ExpireAt != nil {
		r.ExpireAt = timefmt.ISOPtr(&d.ExpireAt.Time)
	}
	if d.User != nil {
		r.User = &resp.PublicUser{ID: d.User.ID, Name: d.User.UniqueName, DisplayName: d.User.Name, Avatar: d.User.Avatar}
	}
	return r
}
