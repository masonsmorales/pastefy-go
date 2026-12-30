package analytics

import (
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// Routes adds the report endpoints under /api/v2/analytics. They answer FeatureDisabledException when analytics is
// off (svc is nil), after the sign-in and permission checks, as the Java server did.
func Routes(a *app.App, svc *Service) {
	r := a.Router
	run := func(c *httpx.Ctx, q *Query) (any, error) {
		if svc == nil {
			return nil, httpx.FeatureDisabled()
		}
		return svc.Query(q)
	}
	// Every visit of every paste (admins)
	r.Get("/api/v2/analytics/admin", func(c *httpx.Ctx) (any, error) {
		if !c.AuthKey.HasPermission("analytics:read") {
			return nil, httpx.PermissionsDenied()
		}
		return run(c, QueryFrom(c, clock(svc)))
	}, "auth", "admin")

	// The visits of one paste (its owner or an admin)
	r.Get("/api/v2/analytics/pastes/{id}", func(c *httpx.Ctx) (any, error) {
		if !c.AuthKey.HasPermission("analytics:read") {
			return nil, httpx.PermissionsDenied()
		}
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil || (!c.User.IsAdmin() && !p.OwnedBy(c.User)) {
			return nil, httpx.PermissionsDenied()
		}
		q := QueryFrom(c, clock(svc))
		q.Filters.Set("paste_key", p.Key)
		return run(c, q)
	}, "auth")

	// The visits of the signed-in user's pastes
	r.Get("/api/v2/analytics/user", func(c *httpx.Ctx) (any, error) {
		if !c.AuthKey.HasPermission("analytics:read") {
			return nil, httpx.PermissionsDenied()
		}
		q := QueryFrom(c, clock(svc))
		q.Filters.Set("paste_user_id", c.User.ID)
		return run(c, q)
	}, "auth")
}

// clock is the service's current time (time.Now when analytics is off).
func clock(svc *Service) time.Time {
	if svc == nil || svc.Now == nil {
		return time.Now()
	}
	return svc.Now()
}
