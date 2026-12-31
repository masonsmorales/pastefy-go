// Package pastes holds the paste endpoints. This file is the shared paste list (used by GET /api/v2/paste, the
// public lists and the user's lists), a port of the Java server's PasteQueryBuilder and PasteQueryParameters.
package pastes

import (
	"errors"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// ListParams are the list parameters of a paste list.
type ListParams struct {
	store.ListParams
	FilterTags     []string // filter_tags=a,b: pastes that have any of these tags
	ShortenContent bool     // shorten_content=true
}

// ParseListParams reads the paste list parameters; the default sort is createdAt (newest first).
func ParseListParams(a *app.App, c *httpx.Ctx) (*ListParams, error) {
	if err := CheckPageParams(c); err != nil {
		return nil, err
	}
	lp, err := a.ListParams(c, "createdAt")
	if err != nil {
		return nil, err
	}
	p := &ListParams{ListParams: lp}
	// Only the caller's own filters and sort are checked; the server's own filters are added after this
	if c.QueryHas("sort") {
		if err := checkSort(p.Sort); err != nil {
			return nil, err
		}
	}
	if err := checkFilters(p.Filters); err != nil {
		return nil, err
	}
	if c.QueryHas("filter_tags") {
		for _, t := range strings.Split(c.Query("filter_tags"), ",") {
			if t != "" {
				p.FilterTags = append(p.FilterTags, t)
			}
		}
	}
	p.ShortenContent = strings.EqualFold(c.Query("shorten_content"), "true")
	return p, nil
}

// filterFields and sortFields are the fields a caller may filter or sort a paste list by, as in the Java server.
// Anything else is refused: with Elasticsearch, a filter on any indexed field (an owner's email address, for one)
// could be used to work that field out one character at a time.
var (
	filterFields = map[string]bool{"key": true, "title": true, "userId": true, "forkedFrom": true, "encrypted": true,
		"type": true, "visibility": true, "storageType": true, "folder": true, "createdAt": true, "updatedAt": true,
		"expireAt": true}
	sortFields      = map[string]bool{"createdAt": true, "updatedAt": true, "expireAt": true, "title": true, "engagementScore": true, "starCount": true}
	filterOperators = map[string]bool{"$eq": true, "$ne": true, "$null": true, "$notNull": true, "$gt": true, "$gte": true, "$lt": true, "$lte": true}
)

func checkSort(sort string) error {
	for _, f := range strings.Split(sort, ",") {
		name := strings.TrimSpace(strings.ReplaceAll(f, "+", ""))
		if !sortFields[name] {
			return httpx.Errorf(400, "Can't sort by \"%s\"", name)
		}
	}
	return nil
}

func checkFilters(filters any) error {
	switch f := filters.(type) {
	case nil:
		return nil
	case []any:
		for _, v := range f {
			if err := checkFilters(v); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		for _, key := range store.SortedKeys(f) {
			value := f[key]
			if key == "$and" || key == "$or" {
				if err := checkFilters(store.ArrayLike(value)); err != nil {
					return err
				}
				continue
			}
			if !filterFields[key] {
				return httpx.Errorf(400, "Can't filter by \"%s\"", key)
			}
			switch v := value.(type) {
			case map[string]any:
				for _, op := range store.SortedKeys(v) {
					if !filterOperators[op] {
						return httpx.Errorf(400, "Unknown filter operator \"%s\"", op)
					}
				}
			case []any:
				return httpx.Errorf(400, "Invalid filter for \"%s\"", key)
			}
		}
		return nil
	default:
		return httpx.Errorf(400, "Invalid filters")
	}
}

// CheckPageParams refuses a page or page_limit that isn't a whole number of at least 1 with 400, as the Java
// server does (a missing or blank value is fine).
func CheckPageParams(c *httpx.Ctx) error {
	for _, name := range []string{"page", "page_limit"} {
		if _, err := store.PositiveInt(c.QueryValues(), name, 1); err != nil {
			return httpx.Errorf(400, "%s", err.Error())
		}
	}
	return nil
}

// SetFilter sets a top-level filter (field -> value or operator object).
func (p *ListParams) SetFilter(field string, value any) *ListParams {
	if p.Filters == nil {
		p.Filters = map[string]any{}
	}
	p.Filters[field] = value
	return p
}

// Guard limits the list to what the requester may see: admins see everything; others see public pastes plus, when
// signed in, their own and the ones they starred, unless the owner has since made a starred paste private.
func (p *ListParams) Guard(c *httpx.Ctx) *ListParams {
	or := []any{}
	if c.User == nil || !c.User.IsAdmin() {
		if c.User != nil {
			starredNotPrivate := map[string]any{"$and": []any{
				map[string]any{"starredBy": c.User.ID},
				map[string]any{"$or": []any{
					map[string]any{"visibility": map[string]any{"$ne": store.VisibilityPrivate}},
					map[string]any{"visibility": map[string]any{"$null": true}},
				}},
			}}
			or = append(or, map[string]any{"userId": c.User.ID}, starredNotPrivate)
		}
		or = append(or, map[string]any{"visibility": store.VisibilityPublic})
	}
	return p.SetFilter("$or", or)
}

// Searcher runs paste lists on Elasticsearch when it is configured (set by the elastic package).
type Searcher interface {
	SearchPastes(c *httpx.Ctx, p *ListParams) ([]*resp.Paste, error)
}

var searcher Searcher

// SetSearcher makes paste lists use Elasticsearch.
func SetSearcher(s Searcher) { searcher = s }

// List returns a page of pastes. With guarded, the list is limited as Guard describes.
func List(a *app.App, c *httpx.Ctx, p *ListParams, guarded bool) ([]*resp.Paste, error) {
	if guarded {
		p.Guard(c)
	}
	if searcher != nil {
		return searcher.SearchPastes(c, p)
	}
	q := store.PastesTable.NewQuery()
	q.Hook = func(field, op, value string) (string, []any, bool) {
		if field != "starredBy" {
			return "", nil, false
		}
		return "EXISTS (SELECT 1 FROM `pastefy_paste_stars` s WHERE s.`paste` = `pastefy_pastes`.`key` AND s.`user_id` = ?)", []any{value}, true
	}
	if len(p.FilterTags) > 0 {
		// Pastes with any of the tags, as the Elasticsearch path does (the Java server's database path ignored
		// filter_tags, so tag pages listed every public paste)
		args := make([]any, len(p.FilterTags))
		for i, t := range p.FilterTags {
			args[i] = t
		}
		q.Where("EXISTS (SELECT 1 FROM `pastefy_paste_tags` t WHERE t.`paste` = `pastefy_pastes`.`key` AND t.`tag` IN ("+store.Placeholders(len(args))+"))", args...)
	}
	if err := q.ApplyFilters(p.Filters); err != nil {
		return nil, filterError(err)
	}
	q.Search(p.Search)

	from := "`pastefy_pastes`"
	sortParam := p.Sort
	if strings.Contains(strings.ReplaceAll(sortParam, "+", ""), "engagementScore") {
		// Most engaged first; pastes without engagement come last
		from += " LEFT JOIN `pastefy_public_paste_engagements` e ON e.`paste_id` = `pastefy_pastes`.`id`"
		asc := strings.Contains(sortParam, "+engagementScore")
		if asc {
			q.OrderRaw("COALESCE(e.`score`, 0) ASC")
		} else {
			q.OrderRaw("COALESCE(e.`score`, 0) DESC")
		}
		var rest []string
		for _, f := range strings.Split(sortParam, ",") {
			if strings.TrimSpace(strings.ReplaceAll(f, "+", "")) != "engagementScore" {
				rest = append(rest, f)
			}
		}
		sortParam = strings.Join(rest, ",")
		q.OrderRaw("`pastefy_pastes`.`id` DESC")
	}
	if err := q.ApplySort(sortParam); err != nil {
		return nil, filterError(err)
	}
	clause, args := q.Clause()
	args = append(args, p.PageLimit, p.PageLimit*(p.Page-1))
	var rows []*store.Paste
	if err := a.DB.Select(&rows, "SELECT `pastefy_pastes`.* FROM "+from+clause+" LIMIT ? OFFSET ?", args...); err != nil {
		return nil, err
	}
	out := make([]*resp.Paste, 0, len(rows))
	for _, row := range rows {
		out = append(out, resp.PasteFor(a, c, row, true, true))
	}
	return out, nil
}

func filterError(err error) error {
	if errors.Is(err, store.ErrUnknownField) {
		return httpx.Validation(err.Error())
	}
	return err
}
