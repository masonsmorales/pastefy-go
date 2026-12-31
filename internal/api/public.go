package api

import (
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// tagJSON is a tag as the Java server wrote its TagListing model.
type tagJSON struct {
	Tag         string  `json:"tag"`
	DisplayName *string `json:"display_name,omitempty"`
	ImageURL    *string `json:"image_url,omitempty"`
	Description *string `json:"description,omitempty"`
	Website     *string `json:"website,omitempty"`
	Icon        *string `json:"icon,omitempty"`
	PasteCount  int     `json:"paste_count"`
}

func newTag(t *store.TagListing) *tagJSON {
	return &tagJSON{
		Tag: t.Tag, DisplayName: t.DisplayName, ImageURL: t.ImageURL, Description: t.Description,
		Website: t.Website, Icon: t.Icon, PasteCount: store.Deref(t.PasteCount),
	}
}

// tags is GET /api/v2/public/tags: a page of tags, most used first, with search and filter[tag]=value.
func (h *handlers) tags(c *httpx.Ctx) (any, error) {
	limit, offset, err := h.pagination(c)
	if err != nil {
		return nil, err
	}
	q := store.TagsTable.NewQuery()
	if err := q.Order("pasteCount", true); err != nil {
		return nil, err
	}
	q.Search(c.Query("search"))
	applyQueryFilter(q, tagFilters, c.QueryValues())
	clause, args := q.Clause()
	var rows []*store.TagListing
	if err := h.a.DB.Select(&rows, "SELECT * FROM `pastefy_tag_listing`"+clause+" LIMIT ? OFFSET ?", append(args, limit, offset)...); err != nil {
		return nil, err
	}
	out := make([]*tagJSON, 0, len(rows))
	for _, t := range rows {
		out = append(out, newTag(t))
	}
	return out, nil
}

// tag is GET /api/v2/public/tags/{tag}. As in the Java server, an unknown tag is created (with no pastes).
func (h *handlers) tag(c *httpx.Ctx) (any, error) {
	return newTag(h.a.Store.TagOrCreate(c.Param("tag"))), nil
}

// publicUser is GET /api/v2/public/user/{name}: a user's public profile by username.
func (h *handlers) publicUser(c *httpx.Ctx) (any, error) {
	u := h.a.Store.UserByName(c.Param("name"))
	if u == nil {
		return nil, httpx.NotFound()
	}
	return resp.NewPublicUser(u), nil
}

// pagination reads page and page_limit for the lists that page with a plain LIMIT and OFFSET. A value that isn't
// a whole number of at least 1 is a 400, as in the Java server.
func (h *handlers) pagination(c *httpx.Ctx) (limit, offset int, err error) {
	if err := pastes.CheckPageParams(c); err != nil {
		return 0, 0, err
	}
	return h.a.Pagination(c)
}
