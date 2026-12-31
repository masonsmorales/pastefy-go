// Package api holds the account and app endpoints: app info and stats, the signed-in user (settings, lists,
// notifications, API keys), folders, the admin user list, and the public tag and user pages. It is a port of the
// Java server's AppController, StatsController, UserController, NotificationController, APIKeyController,
// AdminController, FolderController, TagsController and PublicUserController.
package api

import "github.com/masonsmorales/pastefy-go/internal/app"

// Register adds this area's routes, in the order the Java server registered its controllers.
func Register(a *app.App) {
	h := &handlers{a: a}
	r := a.Router

	r.Get("/api/v2/app/info", h.appInfo)
	r.Get("/api/v2/app/stats", h.stats)

	// UserController: no class-level middleware
	r.Get("/api/v2/user", h.getUser)
	r.Put("/api/v2/user/settings", h.updateSettings, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/user/overview", h.overview, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/user/folders", h.userFolders, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/user/pastes", h.userPastes, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/user/sharedpastes", h.sharedPastes, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/user/starred-pastes", h.starredPastes, "auth", "awaiting-access-check", "blocked-check")

	r.Post("/api/v2/user/notification", h.addNotification, "auth")
	r.Get("/api/v2/user/notification", h.notifications, "auth")
	r.Get("/api/v2/user/notification/readall", h.readAllNotifications, "auth")

	r.Post("/api/v2/user/keys", h.addKey, "auth")
	r.Get("/api/v2/user/keys", h.keys, "auth")
	r.Delete("/api/v2/user/keys/{key}", h.deleteKey, "auth")

	r.Get("/api/v2/admin/users", h.adminUsers, "admin")
	r.Get("/api/v2/admin/users/{id}", h.adminUser, "admin")
	r.Delete("/api/v2/admin/users/{id}", h.adminDeleteUser, "admin")
	r.Put("/api/v2/admin/users/{id}", h.adminEditUser, "admin")

	r.Post("/api/v2/folder", h.createFolder, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/folder", h.folders, "auth-login-required-read")
	r.Get("/api/v2/folder/{id}/delete-summary", h.folderDeleteSummary, "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/folder/{id}", h.folder, "auth-login-required-read", "awaiting-access-check", "blocked-check")
	r.Delete("/api/v2/folder/{id}", h.deleteFolder, "auth", "awaiting-access-check", "blocked-check")

	r.Get("/api/v2/public/tags", h.tags, "public-pastes-endpoint")
	r.Get("/api/v2/public/tags/{tag}", h.tag, "public-pastes-endpoint")
	r.Get("/api/v2/public/user/{name}", h.publicUser, "public-pastes-endpoint")
}

// handlers holds the app for the route handlers.
type handlers struct {
	a *app.App
}
