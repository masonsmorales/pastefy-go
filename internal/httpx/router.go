package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Handler handles a request. The result is written as JSON, except: nil writes nothing more (just the status),
// a string or []byte is written as is, and Raw is written with its content type. Returning ErrNext tries the next
// matching route.
type Handler func(c *Ctx) (any, error)

// Middleware runs before a handler; an error stops the request.
type Middleware func(c *Ctx) error

// Interceptor runs before routing for every request; returning true ends the request (it wrote a response).
type Interceptor func(c *Ctx) bool

type route struct {
	method   string
	segments []string
	with     []Middleware
	handler  Handler
}

// Router matches routes in the order they were added, like the Java server's router.
type Router struct {
	routes       []route
	middlewares  map[string]Middleware
	interceptors []Interceptor
	// NotFound handles requests no route took (default: 404 "Page not found!").
	NotFound Handler
}

// NewRouter returns an empty router.
func NewRouter() *Router {
	return &Router{middlewares: map[string]Middleware{}}
}

// Middleware registers a named middleware.
func (r *Router) Middleware(name string, m Middleware) { r.middlewares[name] = m }

// Intercept adds an interceptor that runs before routing.
func (r *Router) Intercept(i Interceptor) { r.interceptors = append(r.interceptors, i) }

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// Handle adds a route. Patterns use {name} for one path segment and {*:name} for the rest of the path. with names
// registered middleware, run in order.
func (r *Router) Handle(method, pattern string, h Handler, with ...string) {
	rt := route{method: method, segments: splitPath(pattern), handler: h}
	for _, name := range with {
		m, ok := r.middlewares[name]
		if !ok {
			panic("httpx: unknown middleware " + name)
		}
		rt.with = append(rt.with, m)
	}
	r.routes = append(r.routes, rt)
}

// Get adds a GET route.
func (r *Router) Get(pattern string, h Handler, with ...string) {
	r.Handle(http.MethodGet, pattern, h, with...)
}

// Post adds a POST route.
func (r *Router) Post(pattern string, h Handler, with ...string) {
	r.Handle(http.MethodPost, pattern, h, with...)
}

// Put adds a PUT route.
func (r *Router) Put(pattern string, h Handler, with ...string) {
	r.Handle(http.MethodPut, pattern, h, with...)
}

// Delete adds a DELETE route.
func (r *Router) Delete(pattern string, h Handler, with ...string) {
	r.Handle(http.MethodDelete, pattern, h, with...)
}

func (rt *route) match(method string, segs []string) (map[string]string, bool) {
	if rt.method != method && !(method == http.MethodHead && rt.method == http.MethodGet) {
		return nil, false
	}
	params := map[string]string{}
	for i, s := range rt.segments {
		if strings.HasPrefix(s, "{*:") && strings.HasSuffix(s, "}") {
			params[s[3:len(s)-1]] = strings.Join(segs[min(i, len(segs)):], "/")
			return params, true
		}
		if i >= len(segs) {
			return nil, false
		}
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			if segs[i] == "" {
				return nil, false
			}
			params[s[1:len(s)-1]] = segs[i]
			continue
		}
		if s != segs[i] {
			return nil, false
		}
	}
	if len(segs) != len(rt.segments) {
		return nil, false
	}
	return params, true
}

// ServeHTTP routes the request.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	c := &Ctx{W: w, R: req, status: 200, params: map[string]string{}}
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("request %s %s failed: %v\n%s", req.Method, req.URL.Path, rec, debug.Stack())
			if !c.wrote {
				c.writeError(fmt.Errorf("panic: %v", rec))
			}
		}
	}()
	for _, i := range r.interceptors {
		if i(c) {
			if !c.wrote {
				c.W.WriteHeader(c.status)
			}
			return
		}
	}
	// Decode each segment on its own so an escaped "/" stays inside its segment
	raw := strings.Split(strings.Trim(req.URL.EscapedPath(), "/"), "/")
	var segs []string
	for _, s := range raw {
		if s == "" {
			continue
		}
		if d, err := url.PathUnescape(s); err == nil {
			segs = append(segs, d)
		} else {
			segs = append(segs, s)
		}
	}
	for i := range r.routes {
		rt := &r.routes[i]
		params, ok := rt.match(req.Method, segs)
		if !ok {
			continue
		}
		c.params = params
		result, err := func() (any, error) {
			for _, m := range rt.with {
				if err := m(c); err != nil {
					return nil, err
				}
			}
			return rt.handler(c)
		}()
		if errors.Is(err, ErrNext) {
			continue
		}
		c.finish(result, err)
		return
	}
	if r.NotFound != nil {
		result, err := r.NotFound(c)
		c.finish(result, err)
		return
	}
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(404)
	io.WriteString(c.W, "Page not found!")
}

// Raw is a response body with its own content type.
type Raw struct {
	ContentType string
	Body        []byte
}

func (c *Ctx) finish(result any, err error) {
	if err != nil {
		c.writeError(err)
		return
	}
	if c.wrote {
		return
	}
	switch v := result.(type) {
	case nil:
		c.W.WriteHeader(c.status)
	case string:
		if c.W.Header().Get("Content-Type") == "" {
			c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		c.W.WriteHeader(c.status)
		io.WriteString(c.W, v)
	case []byte:
		c.W.WriteHeader(c.status)
		c.W.Write(v)
	case Raw:
		c.W.Header().Set("Content-Type", v.ContentType)
		c.W.WriteHeader(c.status)
		c.W.Write(v.Body)
	default:
		c.JSON(c.status, v)
	}
	c.wrote = true
}

func (c *Ctx) writeError(err error) {
	status, body := NewExceptionResponse(err)
	if status >= 500 {
		log.Printf("request %s %s failed: %v", c.R.Method, c.R.URL.Path, err)
	}
	c.JSON(status, body)
}

// JSON writes v as JSON with the status.
func (c *Ctx) JSON(status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("encoding a response failed: %v", err)
		status, b = 500, []byte(`{"success":false,"exception":"InternalServerError","error":true,"exists":false}`)
	}
	c.W.Header().Set("Content-Type", "application/json")
	c.W.WriteHeader(status)
	c.W.Write(b)
	c.wrote = true
}

// RemoteIP returns the client address without the port.
func RemoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Ctx is the request context.
type Ctx struct {
	W      http.ResponseWriter
	R      *http.Request
	params map[string]string
	status int
	wrote  bool

	// User is the signed-in user (nil when signed out). AuthKey is the key the request used.
	User    *store.User
	AuthKey *store.AuthKey

	body     []byte
	bodyRead bool
	query    url.Values
}

// Param returns a path parameter.
func (c *Ctx) Param(name string) string { return c.params[name] }

// SetParam sets a path parameter (tests).
func (c *Ctx) SetParam(name, value string) { c.params[name] = value }

// Query returns a query parameter ("" when missing).
func (c *Ctx) Query(name string) string { return c.QueryValues().Get(name) }

// QueryHas reports whether the query parameter is present.
func (c *Ctx) QueryHas(name string) bool { return c.QueryValues().Has(name) }

// QueryValues returns the parsed query string.
func (c *Ctx) QueryValues() url.Values {
	if c.query == nil {
		c.query = c.R.URL.Query()
	}
	return c.query
}

// Header returns a request header.
func (c *Ctx) Header(name string) string { return c.R.Header.Get(name) }

// SetHeader sets a response header.
func (c *Ctx) SetHeader(name, value string) { c.W.Header().Set(name, value) }

// Status sets the response status for the result.
func (c *Ctx) Status(code int) { c.status = code }

// Written reports whether a response was written directly.
func (c *Ctx) Written() bool { return c.wrote }

// MarkWritten records that the handler wrote the response itself (for streaming).
func (c *Ctx) MarkWritten() { c.wrote = true }

// LoggedIn reports whether the request is signed in.
func (c *Ctx) LoggedIn() bool { return c.User != nil }

// Body returns the raw request body (read once).
func (c *Ctx) Body() []byte {
	if !c.bodyRead {
		c.bodyRead = true
		if c.R.Body != nil {
			b, err := io.ReadAll(io.LimitReader(c.R.Body, 64<<20))
			if err == nil {
				c.body = b
			}
		}
	}
	return c.body
}

// Bind reads a JSON (or form-encoded) body into dst. Field names are snake_case, as in the Java server's API.
// An empty body counts as {}.
func (c *Ctx) Bind(dst any) error {
	body := c.Body()
	ct := strings.ToLower(c.Header("Content-Type"))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		vals, err := url.ParseQuery(string(body))
		if err != nil {
			return Parse("The form data can't be read")
		}
		m := map[string]any{}
		for k, v := range vals {
			if len(v) == 1 {
				m[k] = v[0]
			} else {
				m[k] = v
			}
		}
		body, _ = json.Marshal(m)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		body = []byte("{}")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return Validation("Invalid value for " + te.Field)
		}
		return Parse("The request body isn't valid JSON")
	}
	return nil
}

// Redirect sends a redirect.
func (c *Ctx) Redirect(location string, code int) {
	http.Redirect(c.W, c.R, location, code)
	c.wrote = true
}
