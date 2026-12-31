package pastes

import (
	"log"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
)

// Register adds the paste routes: pastes, raw contents, uploads, comments, tags, stars, thumbnails, the public paste
// lists, the curl form upload and the server-rendered meta tags of paste and tag pages. Middleware lists follow the
// Java controllers (class-level names first, then the method's).
func Register(a *app.App) {
	r := a.Router
	a.BeforeServe(func() { initUploads(a) })

	// PasteController (/api/v2/paste)
	r.Post("/api/v2/paste", create(a), "rate-limiter", "auth-login-required-create", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/paste", list(a), "auth-login-required-read")
	r.Put("/api/v2/paste/{id}", edit(a), "auth", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/paste/{id}", get(a), "auth-login-required-read", "awaiting-access-check", "blocked-check")
	r.Delete("/api/v2/paste/{id}", remove(a), "auth", "awaiting-access-check", "blocked-check")
	r.Put("/api/v2/paste/{id}/tags", setTags(a), "auth-login-required-read", "awaiting-access-check", "blocked-check")
	r.Post("/api/v2/paste/{id}/star", star(a), "auth-login-required-read", "awaiting-access-check", "blocked-check", "auth")
	r.Delete("/api/v2/paste/{id}/star", unstar(a), "auth-login-required-read", "awaiting-access-check", "blocked-check", "auth")
	r.Post("/api/v2/paste/{id}/friend", addFriend(a), "auth", "awaiting-access-check", "blocked-check")
	r.Post("/api/v2/paste/{id}/ai-analysis", aiAnalysis(a), "admin")

	// PasteFileController
	r.Post("/api/v2/paste/file", upload(a), "rate-limiter", "auth-login-required-create", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/paste/{id}/file", fileDownload(a), "auth-login-required-read", "awaiting-access-check", "blocked-check")

	// PasteCommentsController
	r.Get("/api/v2/paste/{pasteId}/comments", comments(a), "auth-login-required-read", "awaiting-access-check", "blocked-check")
	r.Get("/api/v2/paste/{pasteId}/comments/markers", commentMarkers(a), "auth-login-required-read", "awaiting-access-check", "blocked-check")
	r.Post("/api/v2/paste/{pasteId}/comments", createComment(a), "rate-limiter", "auth", "awaiting-access-check", "blocked-check")
	r.Delete("/api/v2/paste/{pasteId}/comments/{commentId}", deleteComment(a), "rate-limiter", "auth", "awaiting-access-check", "blocked-check")

	// PublicPastesController
	r.Get("/api/v2/public-pastes", publicPastes(a), "auth-login-required-read", "public-pastes-endpoint")
	r.Get("/api/v2/public-pastes/trending", trendingPastes(a), "auth-login-required-read", "public-pastes-endpoint")
	r.Get("/api/v2/public-pastes/latest", latestPastes(a), "auth-login-required-read", "public-pastes-endpoint")

	// FormDataPasteController (curl -F 'f=@file' pastefy.app)
	fd := formDataPaste(a)
	r.Post("/", fd, "rate-limiter", "auth-login-required-create", "awaiting-access-check", "blocked-check")
	r.Post("/api/asciicasts", fd, "rate-limiter", "auth-login-required-create", "awaiting-access-check", "blocked-check")

	// RawController and PasteThumbnailController
	r.Get("/{id}/raw", raw(a), "auth-login-required-read")
	r.Get("/{id}/thumbnail.png", thumbnail(a), "auth-login-required-read", "image-rate-limiter")

	// PasteMetaController and TagMetaController: these fall through to the web app when meta tags are off, and
	// for signed-out visitors when PASTEFY_LOGIN_REQUIRED is on
	seo := &seoRenderer{a: a}
	r.Get("/{paste}", pasteMeta(a, seo))
	r.Get("/tags/{tag}", tagMeta(a, seo))
}

// initUploads creates the upload directory when the server starts, as the Java server did.
func initUploads(a *app.App) {
	if !a.Files.Enabled() {
		log.Printf("FILE UPLOADS: turned off (PASTEFY_UPLOAD_MAX_SIZE=0)")
		return
	}
	if err := a.Files.Init(); err != nil {
		log.Printf("FILE UPLOADS: can't use the upload directory %s (%v). Uploads will fail until it is writable.", a.Files.Root(), err)
		return
	}
	log.Printf("FILE UPLOADS: up to %s per file, stored in %s", config.HumanSize(a.Files.MaxSize()), a.Files.Root())
}
