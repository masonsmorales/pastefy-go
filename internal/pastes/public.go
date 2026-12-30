package pastes

import (
	"strconv"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// trendingWindow is how far back ?trending looks.
const trendingWindow = 4 * 24 * time.Hour

// publicPastes is GET /api/v2/public-pastes.
func publicPastes(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		p, err := ParseListParams(a, c)
		if err != nil {
			return nil, err
		}
		p.SetFilter("visibility", store.VisibilityPublic)
		return List(a, c, p, true)
	}
}

// filterDate formats a time for a createdAt list filter, as the Java server's ListQueryParameters.fromDate did:
// milliseconds for Elasticsearch, otherwise the database's own text form.
func filterDate(a *app.App, t time.Time) string {
	if a.ElasticEnabled {
		return strconv.FormatInt(t.UnixMilli(), 10)
	}
	if a.DB.Driver == "sqlite" {
		// SQLite rows hold UTC times (see store.DB)
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// trendingPastes is GET /api/v2/public-pastes/trending: public, unencrypted pastes by engagement; with ?trending
// only those created in the last four days.
func trendingPastes(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		p, err := ParseListParams(a, c)
		if err != nil {
			return nil, err
		}
		p.SetFilter("visibility", store.VisibilityPublic)
		p.SetFilter("encrypted", "false")
		p.Sort = "engagementScore"
		if c.QueryHas("trending") {
			p.SetFilter("createdAt", map[string]any{"$gt": filterDate(a, time.Now().Add(-trendingWindow))})
		}
		return List(a, c, p, true)
	}
}

// latestPastes is GET /api/v2/public-pastes/latest: public pastes, newest first.
func latestPastes(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		p, err := ParseListParams(a, c)
		if err != nil {
			return nil, err
		}
		p.SetFilter("visibility", store.VisibilityPublic)
		p.Sort = "createdAt"
		return List(a, c, p, true)
	}
}
