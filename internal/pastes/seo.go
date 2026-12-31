package pastes

import (
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Server-rendered meta tags (PASTEFY_META_TAGS=true): paste and tag pages get a title, description, Open Graph and
// Twitter tags and a short text version of the page in index.html, for link previews and search engines.

const (
	metaStartTag       = "<!--META_TAGS-->"
	metaEndTag         = "<!--META_TAGS_END-->"
	metaReplacement    = "<!--META_TAGS_REPLACEMENT-->"
	titleReplacement   = "<!--TITLE_REPLACEMENT-->"
	contentReplacement = "<!--SEO_CONTENT_REPLACEMENT-->"

	seoDefaultTitle       = "Paste"
	seoDescriptionMax     = 180
	seoDefaultPreviewLen  = 4096
	seoMaxPreviewLen      = 16384
	seoTitleMax           = 120
	seoTagDescriptionMax  = 180
	seoPasteIDPatternText = `^[A-Za-z0-9_-]{8}$`
)

var (
	titleTagPattern   = regexp.MustCompile(`(?is)<title\b[^>]*>.*?</title>`)
	appMountPattern   = regexp.MustCompile(`(?is)(<div[\s\x0B]+id=["']app["'][^>]*>)[\s\x0B]*</div>`)
	httpSchemePattern = regexp.MustCompile(`(?i)^https?://`)
	anySchemePattern  = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)
	seoPasteIDPattern = regexp.MustCompile(seoPasteIDPatternText)
	// javaWhitespace is Java's \s: space, tab, newline, vertical tab, form feed, carriage return
	javaWhitespace = regexp.MustCompile(`[ \t\n\x0B\f\r]+`)
	multiSlash     = regexp.MustCompile(`/{2,}`)
)

// prepareSEOHTML turns index.html into a template with the title, meta tags and page content as placeholders. It
// returns "" when index.html lacks the markers.
func prepareSEOHTML(source string) string {
	start := strings.Index(source, metaStartTag)
	if start < 0 {
		log.Printf("Unable to find SEO metadata placeholders in static/index.html")
		return ""
	}
	end := strings.Index(source[start+len(metaStartTag):], metaEndTag)
	if end < 0 {
		log.Printf("Unable to find SEO metadata placeholders in static/index.html")
		return ""
	}
	end += start + len(metaStartTag)
	html := source[:start] + metaReplacement + source[end+len(metaEndTag):]

	m := appMountPattern.FindStringSubmatchIndex(html)
	if m == nil {
		log.Printf("Unable to find the Vue app mount element in static/index.html")
		return ""
	}
	html = html[:m[0]] + html[m[2]:m[3]] + contentReplacement + "</div>" + html[m[1]:]

	if t := titleTagPattern.FindStringIndex(html); t != nil {
		return html[:t[0]] + "<title>" + titleReplacement + "</title>" + html[t[1]:]
	}
	endHead := strings.Index(html, "</head>")
	if endHead < 0 {
		log.Printf("Unable to find a head element in static/index.html")
		return ""
	}
	return html[:endHead] + "<title>" + titleReplacement + "</title>" + html[endHead:]
}

// seoRenderer fills the prepared index.html. It is built from a.HomeHTML on first use (the web app is set up after
// the routes).
type seoRenderer struct {
	a      *app.App
	mu     sync.Mutex
	source string
	html   string
}

func (s *seoRenderer) template() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.a.HomeHTML != s.source {
		s.source = s.a.HomeHTML
		s.html = ""
		if s.source != "" {
			s.html = prepareSEOHTML(s.source)
		}
	}
	return s.html
}

func (s *seoRenderer) enabled() bool {
	return strings.EqualFold(s.a.Cfg.Get("pastefy.metatags", "false"), "true")
}

// render writes the page, or returns ErrNext when meta tags are off or build returns nil, so the web app's own
// routes answer instead.
func (s *seoRenderer) render(c *httpx.Ctx, build func() *seoPage) (any, error) {
	if !s.enabled() {
		return nil, httpx.ErrNext
	}
	html := s.template()
	if html == "" {
		return nil, httpx.ErrNext
	}
	page := build()
	if page == nil {
		return nil, httpx.ErrNext
	}
	c.SetHeader("Content-Type", "text/html; charset=UTF-8")
	out := strings.ReplaceAll(html, titleReplacement, escapeHTML(page.title))
	out = strings.ReplaceAll(out, metaReplacement, page.tagsHTML())
	out = strings.ReplaceAll(out, contentReplacement, page.content)
	return out, nil
}

// baseURL is SERVER_NAME cleaned up: an https:// scheme is added when it has none, and doubled or trailing slashes
// are removed.
func (s *seoRenderer) baseURL() string {
	base := javaTrim(s.a.Cfg.Get("server.name", "http://localhost"))
	if base == "" {
		return "http://localhost"
	}
	if !httpSchemePattern.MatchString(base) {
		base = "https://" + anySchemePattern.ReplaceAllString(base, "")
	}
	i := strings.Index(base, "://") + 3
	scheme, rest := base[:i], base[i:]
	rest = strings.TrimLeft(rest, "/")
	rest = multiSlash.ReplaceAllString(rest, "/")
	rest = strings.TrimRight(rest, "/")
	if rest == "" {
		return "http://localhost"
	}
	return scheme + rest
}

func (s *seoRenderer) absoluteURL(pathOrURL string) string {
	v := javaTrim(pathOrURL)
	if v == "" {
		return s.baseURL()
	}
	if httpSchemePattern.MatchString(v) {
		return v
	}
	if !strings.HasPrefix(v, "/") {
		v = "/" + v
	}
	return s.baseURL() + v
}

func (s *seoRenderer) page(canonicalPath, title, description string) *seoPage {
	p := &seoPage{r: s, canonicalURL: s.absoluteURL(canonicalPath), title: title}
	p.meta("description", description)
	p.openGraph("og:site_name", "Pastefy")
	p.setType("website")
	p.openGraph("og:title", title)
	p.openGraph("og:description", description)
	p.openGraph("og:url", p.canonicalURL)
	p.twitter("twitter:card", "summary")
	p.twitter("twitter:title", title)
	p.twitter("twitter:description", description)
	p.twitter("twitter:url", p.canonicalURL)
	return p
}

// orderedTags keeps tags in the order they were first set; setting a tag again changes its value in place (like
// Java's LinkedHashMap).
type orderedTags struct {
	keys   []string
	values map[string]string
}

func (o *orderedTags) set(k, v string) {
	if o.values == nil {
		o.values = map[string]string{}
	}
	if _, ok := o.values[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.values[k] = v
}

// seoPage is one page's title, tags and content.
type seoPage struct {
	r            *seoRenderer
	canonicalURL string
	title        string
	seo, og, tw  orderedTags
	content      string
}

func (p *seoPage) meta(name, value string) *seoPage      { p.seo.set(name, value); return p }
func (p *seoPage) openGraph(name, value string) *seoPage { p.og.set(name, value); return p }
func (p *seoPage) twitter(name, value string) *seoPage   { p.tw.set(name, value); return p }
func (p *seoPage) setType(t string) *seoPage             { return p.openGraph("og:type", t) }

func (p *seoPage) image(pathOrURL string) *seoPage {
	if javaTrim(pathOrURL) == "" {
		return p
	}
	u := p.r.absoluteURL(pathOrURL)
	p.openGraph("og:image", u)
	p.twitter("twitter:card", "summary_large_image")
	p.twitter("twitter:image", u)
	return p
}

func (p *seoPage) tagsHTML() string {
	var b strings.Builder
	write := func(attr string, tags orderedTags) {
		for _, k := range tags.keys {
			b.WriteString(`<meta ` + attr + `="` + escapeHTML(k) + `" content="` + escapeHTML(tags.values[k]) + `" />`)
		}
	}
	write("name", p.seo)
	b.WriteString(`<link rel="canonical" href="` + escapeHTML(p.canonicalURL) + `" />`)
	write("property", p.og)
	write("name", p.tw)
	return b.String()
}

// escapeHTML escapes &, <, > and " (the characters Apache Commons' escapeHtml4 changes that matter in HTML). Other
// characters are kept as UTF-8 instead of being written as named entities; browsers read both the same.
func escapeHTML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// seoTruncate cuts s to max code points, ending in "..." when it was cut.
func seoTruncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-3]) + "..."
}

func truncateWithoutEllipsis(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// pathSegment encodes a value like Java's URLEncoder (UTF-8), with %20 for spaces.
func pathSegment(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '*', c == '_':
			b.WriteByte(c)
		default:
			b.WriteString("%" + strings.ToUpper(hexByte(c)))
		}
	}
	return b.String()
}

func hexByte(c byte) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[c>>4], digits[c&15]})
}

func collapse(s string) string { return javaWhitespace.ReplaceAllString(javaTrim(s), " ") }

type seoAuthor struct{ displayName, username, profileURL string }

// pasteMeta is GET /{paste}: the paste page with its meta tags.
// readNeedsSignIn reports whether PASTEFY_LOGIN_REQUIRED is on and the visitor isn't signed in (or is blocked or
// waiting for access), the same rule as the auth-login-required-read middleware. Link previews then show nothing.
func readNeedsSignIn(a *app.App, c *httpx.Ctx) bool {
	return a.LoginRequiredForRead && (c.User == nil || !c.User.RoleCheck())
}

func pasteMeta(a *app.App, s *seoRenderer) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		id := c.Param("paste")
		return s.render(c, func() *seoPage {
			if readNeedsSignIn(a, c) || !seoPasteIDPattern.MatchString(id) {
				return nil
			}
			p := a.Store.PasteByKey(id)
			// (The Java server failed with a NullPointerException for an unknown 8-character path such as
			// /settings; here the web app answers it.)
			if p == nil || p.IsPrivate() || p.IsEncrypted() {
				return nil
			}
			ai := a.Store.AIInfo(p)
			var aiDescription *string
			if ai != nil && ai.Description != nil {
				aiDescription = ai.Description
			}
			title := seoDefaultTitle
			if p.Title != nil && javaTrim(*p.Title) != "" {
				title = seoTruncate(collapse(*p.Title), seoTitleMax)
			}
			var author *seoAuthor
			if p.IsPublic() {
				author = pasteAuthor(a, s, p)
			}
			descTitle := title
			if aiDescription != nil {
				descTitle += " | " + *aiDescription
			}
			description := pasteDescription(descTitle, author)
			path := "/" + id
			content := ""
			if p.IsPublic() {
				content = pasteSEOContent(a, s, p, title, author, aiDescription)
			}
			page := s.page(path, title, description).setType("article").image(path + "/thumbnail.png")
			page.content = content
			if author != nil {
				page.meta("author", author.displayName+" (@"+author.username+")")
				page.openGraph("article:author", author.profileURL)
				page.twitter("twitter:creator", "@"+author.username)
			}
			return page
		})
	}
}

func pasteDescription(title string, author *seoAuthor) string {
	if title == seoDefaultTitle {
		if author == nil {
			return "View this paste on Pastefy."
		}
		return "View this paste by @" + author.username + " on Pastefy."
	}
	if author != nil {
		return seoTruncate(`View "`+title+`" by @`+author.username+" on Pastefy.", seoDescriptionMax)
	}
	return seoTruncate(`View "`+title+`" on Pastefy.`, seoDescriptionMax)
}

func pasteAuthor(a *app.App, s *seoRenderer, p *store.Paste) *seoAuthor {
	if p.UserID == nil {
		return nil
	}
	u := a.Store.UserByID(*p.UserID)
	if u == nil || u.UniqueName == nil || javaTrim(*u.UniqueName) == "" {
		return nil
	}
	username := javaTrim(*u.UniqueName)
	display := username
	if u.Name != nil && javaTrim(*u.Name) != "" {
		display = javaTrim(*u.Name)
	}
	return &seoAuthor{displayName: display, username: username, profileURL: s.absoluteURL("/@" + pathSegment(username))}
}

func pasteSEOContent(a *app.App, s *seoRenderer, p *store.Paste, title string, author *seoAuthor, aiDescription *string) string {
	var content string
	if p.IsFile() {
		if f := a.Store.PasteFileFor(p.Key); f != nil {
			content = "File: " + store.Deref(f.FileName) + " (" + config.HumanSize(store.Deref(f.Size)) + ")"
		}
	} else {
		content = a.Store.Content(p, false)
	}
	previewLength := a.Cfg.Int("pastefy.metatags.previewlength", seoDefaultPreviewLen)
	previewLength = max(0, min(previewLength, seoMaxPreviewLen))
	preview := truncateWithoutEllipsis(content, previewLength)

	authorHTML := ""
	if author != nil {
		authorHTML = `<p>By <a href="` + escapeHTML(author.profileURL) + `">` + escapeHTML(author.displayName) +
			" (@" + escapeHTML(author.username) + ")</a></p>"
	}
	tagsHTML := "<h2>Tags</h2>"
	for _, t := range a.Store.Tags(p) {
		tag := javaTrim(t)
		if tag != "" {
			tagURL := s.absoluteURL("/tags/" + pathSegment(tag))
			tagsHTML += `<a href="` + escapeHTML(tagURL) + `" class="seo-tag">` + escapeHTML(tag) + "</a> "
		}
	}
	descriptionHTML := ""
	if aiDescription != nil {
		descriptionHTML = "<h2>Description</h2><p>" + escapeHTML(*aiDescription) + "</p>"
	}
	return `<main id="seo-content">` +
		`<h1 title="paste-title">` + escapeHTML(title) + "</h1>" +
		authorHTML +
		"<p>View and share code snippets on Pastefy.</p>" +
		"<pre><code>" + escapeHTML(preview) + "</code></pre>" +
		tagsHTML +
		descriptionHTML +
		"</main>"
}

// tagMeta is GET /tags/{tag}: the tag page with its meta tags.
func tagMeta(a *app.App, s *seoRenderer) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		tag := c.Param("tag")
		return s.render(c, func() *seoPage {
			if readNeedsSignIn(a, c) || !a.PublicPastesEnabled || javaTrim(tag) == "" {
				return nil
			}
			listing := a.Store.TagOrCreate(tag)
			name := listing.Tag
			if listing.DisplayName != nil && javaTrim(*listing.DisplayName) != "" {
				name = *listing.DisplayName
			}
			name = seoTruncate(collapse(name), seoTitleMax)
			description := tagDescription(listing, name)
			page := s.page("/tags/"+pathSegment(listing.Tag), name+" | Pastefy", description)
			page.content = `<main id="seo-content">` +
				"<h1>" + escapeHTML(name) + "</h1>" +
				"<p>" + escapeHTML(description) + "</p>" +
				"<p>Public pastes: " + strconv.Itoa(store.Deref(listing.PasteCount)) + "</p>" +
				"</main>"
			if listing.ImageURL != nil && javaTrim(*listing.ImageURL) != "" {
				page.image(*listing.ImageURL)
			}
			return page
		})
	}
}

func tagDescription(t *store.TagListing, name string) string {
	if t.Description != nil && javaTrim(*t.Description) != "" {
		return seoTruncate(collapse(*t.Description), seoTagDescriptionMax)
	}
	return seoTruncate(`Explore public pastes tagged "`+name+`" on Pastefy.`, seoTagDescriptionMax)
}
