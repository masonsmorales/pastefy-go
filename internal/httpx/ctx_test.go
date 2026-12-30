package httpx

import (
	"bytes"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/store"
)

// quietLog discards the standard logger's output for the test (the router logs 500s and panics).
func quietLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return &buf
}

func TestCtxQueryHelpers(t *testing.T) {
	r := NewRouter()
	r.Get("/q", func(c *Ctx) (any, error) {
		vals := c.QueryValues()
		return map[string]any{
			"a":       c.Query("a"),
			"missing": c.Query("missing"),
			"hasA":    c.QueryHas("a"),
			"hasE":    c.QueryHas("empty"),
			"hasM":    c.QueryHas("missing"),
			"multi":   vals["m"],
			"same":    len(c.QueryValues()) == len(vals),
		}, nil
	})
	_, body, _ := do(r, "GET", "/q?a=1&empty=&m=x&m=y", "")
	want := `{"a":"1","hasA":true,"hasE":true,"hasM":false,"missing":"","multi":["x","y"],"same":true}`
	if body != want {
		t.Errorf("got %s, want %s", body, want)
	}
}

func TestCtxParamsHeadersStatus(t *testing.T) {
	r := NewRouter()
	r.Get("/p/{id}", func(c *Ctx) (any, error) {
		c.SetParam("extra", "e")
		c.SetHeader("X-Test", c.Header("X-In"))
		c.Status(http.StatusAccepted)
		return c.Param("id") + "/" + c.Param("extra") + "/" + c.Param("nope"), nil
	})
	req := httptest.NewRequest("GET", "/p/abc", nil)
	req.Header.Set("X-In", "hello")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 202 || w.Body.String() != "abc/e/" || w.Header().Get("X-Test") != "hello" {
		t.Errorf("got %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("string result content type %q", ct)
	}
}

func TestCtxRedirectAndWritten(t *testing.T) {
	r := NewRouter()
	r.Get("/go", func(c *Ctx) (any, error) {
		if c.Written() {
			t.Error("Written before writing")
		}
		c.Redirect("/elsewhere", http.StatusFound)
		if !c.Written() {
			t.Error("Written false after Redirect")
		}
		// The result is ignored once the handler wrote the response
		return "ignored", nil
	})
	r.Get("/stream", func(c *Ctx) (any, error) {
		c.W.WriteHeader(206)
		io.WriteString(c.W, "chunk")
		c.MarkWritten()
		if !c.Written() {
			t.Error("Written false after MarkWritten")
		}
		return map[string]string{"ignored": "yes"}, nil
	})
	code, body, h := do(r, "GET", "/go", "")
	if code != 302 || h.Get("Location") != "/elsewhere" || strings.Contains(body, "ignored") {
		t.Errorf("redirect: %d %v %q", code, h, body)
	}
	if code, body, _ := do(r, "GET", "/stream", ""); code != 206 || body != "chunk" {
		t.Errorf("stream: %d %q", code, body)
	}
}

func TestCtxLoggedIn(t *testing.T) {
	c := &Ctx{}
	if c.LoggedIn() {
		t.Error("nil user is logged in")
	}
	c.User = &store.User{ID: "u1"}
	if !c.LoggedIn() {
		t.Error("user not logged in")
	}
}

func TestInterceptors(t *testing.T) {
	r := NewRouter()
	var order []string
	r.Intercept(func(c *Ctx) bool { order = append(order, "first"); c.SetHeader("X-First", "1"); return false })
	r.Intercept(func(c *Ctx) bool {
		order = append(order, "second")
		if c.R.Method == http.MethodOptions {
			c.Status(204)
			return true
		}
		return false
	})
	r.Intercept(func(c *Ctx) bool {
		if c.R.URL.Path == "/written" {
			c.JSON(299, map[string]bool{"intercepted": true})
			return true
		}
		return false
	})
	r.Get("/x", func(c *Ctx) (any, error) { order = append(order, "handler"); return "ok", nil })

	code, body, h := do(r, "OPTIONS", "/x", "")
	if code != 204 || body != "" || h.Get("X-First") != "1" {
		t.Errorf("options: %d %q %v", code, body, h)
	}
	if strings.Join(order, ",") != "first,second" {
		t.Errorf("order %v", order)
	}
	order = nil
	if code, body, _ := do(r, "GET", "/x", ""); code != 200 || body != "ok" || strings.Join(order, ",") != "first,second,handler" {
		t.Errorf("get: %d %q %v", code, body, order)
	}
	if code, body, _ := do(r, "GET", "/written", ""); code != 299 || body != `{"intercepted":true}` {
		t.Errorf("interceptor that wrote: %d %q", code, body)
	}
}

func TestRouteMethods(t *testing.T) {
	r := NewRouter()
	r.Get("/r", func(c *Ctx) (any, error) { return "get", nil })
	r.Post("/r", func(c *Ctx) (any, error) { return "post", nil })
	r.Put("/r", func(c *Ctx) (any, error) { return "put", nil })
	r.Delete("/r", func(c *Ctx) (any, error) { return "delete", nil })
	r.Handle("PATCH", "/r", func(c *Ctx) (any, error) { return "patch", nil })
	for _, m := range []string{"GET", "POST", "PUT", "DELETE", "PATCH"} {
		if code, body, _ := do(r, m, "/r", ""); code != 200 || body != strings.ToLower(m) {
			t.Errorf("%s: %d %q", m, code, body)
		}
	}
	// HEAD is served by the GET route
	if code, _, _ := do(r, "HEAD", "/r", ""); code != 200 {
		t.Errorf("HEAD: %d", code)
	}
	if code, _, _ := do(r, "OPTIONS", "/r", ""); code != 404 {
		t.Errorf("OPTIONS: %d", code)
	}
}

func TestUnknownMiddlewarePanics(t *testing.T) {
	defer func() {
		if rec := recover(); rec == nil || !strings.Contains(rec.(string), "unknown middleware nope") {
			t.Errorf("recover() = %v", rec)
		}
	}()
	NewRouter().Get("/", func(c *Ctx) (any, error) { return nil, nil }, "nope")
}

func TestMiddlewareOrder(t *testing.T) {
	r := NewRouter()
	var order []string
	r.Middleware("a", func(c *Ctx) error { order = append(order, "a"); return nil })
	r.Middleware("b", func(c *Ctx) error { order = append(order, "b"); return nil })
	r.Middleware("stop", func(c *Ctx) error { order = append(order, "stop"); return Authentication() })
	r.Get("/ok", func(c *Ctx) (any, error) { order = append(order, "h"); return nil, nil }, "b", "a")
	r.Get("/stop", func(c *Ctx) (any, error) { order = append(order, "h"); return nil, nil }, "a", "stop", "b")
	do(r, "GET", "/ok", "")
	if strings.Join(order, ",") != "b,a,h" {
		t.Errorf("ok order %v", order)
	}
	order = nil
	code, _, _ := do(r, "GET", "/stop", "")
	if code != 401 || strings.Join(order, ",") != "a,stop" {
		t.Errorf("stop: %d %v", code, order)
	}
}

func TestPatternMatching(t *testing.T) {
	r := NewRouter()
	r.Get("/a/{id}/b", func(c *Ctx) (any, error) { return "id=" + c.Param("id"), nil })
	r.Get("/files/{*:rest}", func(c *Ctx) (any, error) { return "rest=" + c.Param("rest"), nil })
	r.Get("/exact", func(c *Ctx) (any, error) { return "exact", nil })
	tests := []struct {
		path string
		code int
		body string
	}{
		{"/a/1/b", 200, "id=1"},
		{"/a/1/b/", 200, "id=1"},
		{"/a/1", 404, "Page not found!"},
		{"/a/1/b/c", 404, "Page not found!"},
		{"/files", 200, "rest="},
		{"/files/x/y/z.txt", 200, "rest=x/y/z.txt"},
		{"/files/a%20b", 200, "rest=a b"},
		{"/files/bad%zzescape", 200, "rest=bad%zzescape"},
		{"/exact", 200, "exact"},
		{"/exact/more", 404, "Page not found!"},
		{"//exact//", 200, "exact"},
		{"/a//1/b", 200, "id=1"},
	}
	for _, tt := range tests {
		req := &http.Request{Method: "GET", URL: &url.URL{Path: tt.path, RawPath: tt.path}, Header: http.Header{}, RemoteAddr: "192.0.2.1:1234"}
		if strings.Contains(tt.path, "%") {
			p, err := url.PathUnescape(tt.path)
			if err != nil {
				p = tt.path
			}
			req.URL.Path = p
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tt.code || w.Body.String() != tt.body {
			t.Errorf("%s: %d %q, want %d %q", tt.path, w.Code, w.Body.String(), tt.code, tt.body)
		}
	}
}

func TestNotFoundHandler(t *testing.T) {
	r := NewRouter()
	r.NotFound = func(c *Ctx) (any, error) { return nil, NotFound("custom") }
	code, body, _ := do(r, "GET", "/nothing", "")
	if code != 404 || !strings.Contains(body, `"message":"custom"`) {
		t.Errorf("got %d %s", code, body)
	}
}

func TestErrNextFallsThroughToNotFound(t *testing.T) {
	r := NewRouter()
	r.Get("/x", func(c *Ctx) (any, error) { return nil, ErrNext })
	if code, body, _ := do(r, "GET", "/x", ""); code != 404 || body != "Page not found!" {
		t.Errorf("got %d %q", code, body)
	}
}

func TestResultKinds(t *testing.T) {
	quietLog(t)
	r := NewRouter()
	r.Get("/nil", func(c *Ctx) (any, error) { c.Status(204); return nil, nil })
	r.Get("/bytes", func(c *Ctx) (any, error) { return []byte{0, 1, 2}, nil })
	r.Get("/raw", func(c *Ctx) (any, error) { return Raw{ContentType: "image/png", Body: []byte("png")}, nil })
	r.Get("/string-ct", func(c *Ctx) (any, error) { c.SetHeader("Content-Type", "text/html"); return "<b>", nil })
	r.Get("/json", func(c *Ctx) (any, error) { c.Status(201); return []int{1, 2}, nil })
	r.Get("/badjson", func(c *Ctx) (any, error) { return map[string]float64{"x": math.Inf(1)}, nil })
	r.Get("/err", func(c *Ctx) (any, error) { return "ignored", io.ErrUnexpectedEOF })
	r.Get("/panic", func(c *Ctx) (any, error) { panic("boom") })
	r.Get("/panic-after-write", func(c *Ctx) (any, error) { c.JSON(200, "partial"); panic("late boom") })

	tests := []struct {
		path, ct, body string
		code           int
	}{
		{"/nil", "", "", 204},
		{"/bytes", "", "\x00\x01\x02", 200},
		{"/raw", "image/png", "png", 200},
		{"/string-ct", "text/html", "<b>", 200},
		{"/json", "application/json", "[1,2]", 201},
		{"/badjson", "application/json", `{"success":false,"exception":"InternalServerError","error":true,"exists":false}`, 500},
		{"/err", "application/json", `{"success":false,"exception":"InternalServerError","error":true,"exists":false}`, 500},
		{"/panic", "application/json", `{"success":false,"exception":"InternalServerError","error":true,"exists":false}`, 500},
		{"/panic-after-write", "application/json", `"partial"`, 200},
	}
	for _, tt := range tests {
		code, body, h := do(r, "GET", tt.path, "")
		if code != tt.code || body != tt.body {
			t.Errorf("%s: %d %q, want %d %q", tt.path, code, body, tt.code, tt.body)
		}
		if tt.ct != "" && h.Get("Content-Type") != tt.ct {
			t.Errorf("%s: content type %q, want %q", tt.path, h.Get("Content-Type"), tt.ct)
		}
	}
}

func TestBind(t *testing.T) {
	type dst struct {
		Name  string   `json:"name"`
		Count int      `json:"count"`
		Tags  []string `json:"tags"`
	}
	tests := []struct {
		name, ct, body string
		want           dst
		errName        string
		errMsg         string
	}{
		{"json", "application/json", `{"name":"n","count":2}`, dst{Name: "n", Count: 2}, "", ""},
		{"empty body is {}", "application/json", "", dst{}, "", ""},
		{"whitespace body is {}", "application/json", "  \n ", dst{}, "", ""},
		{"no content type", "", `{"name":"x"}`, dst{Name: "x"}, "", ""},
		{"wrong type", "application/json", `{"count":"two"}`, dst{}, "ValidationException", "Invalid value for count"},
		{"broken json", "application/json", `{"name":`, dst{}, "ParseException", "The request body isn't valid JSON"},
		{"form", "application/x-www-form-urlencoded; charset=UTF-8", "name=a+b&tags=x&tags=y", dst{Name: "a b", Tags: []string{"x", "y"}}, "", ""},
		{"form upper case", "APPLICATION/X-WWW-FORM-URLENCODED", "name=up", dst{Name: "up"}, "", ""},
		{"empty form", "application/x-www-form-urlencoded", "", dst{}, "", ""},
		{"broken form", "application/x-www-form-urlencoded", "name=%zz", dst{}, "ParseException", "The form data can't be read"},
		{"form value of wrong type", "application/x-www-form-urlencoded", "count=3", dst{}, "ValidationException", "Invalid value for count"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", strings.NewReader(tt.body))
			if tt.ct != "" {
				req.Header.Set("Content-Type", tt.ct)
			}
			c := &Ctx{W: httptest.NewRecorder(), R: req, params: map[string]string{}}
			var got dst
			err := c.Bind(&got)
			if tt.errName == "" {
				if err != nil {
					t.Fatalf("error %v", err)
				}
				if got.Name != tt.want.Name || got.Count != tt.want.Count || strings.Join(got.Tags, ",") != strings.Join(tt.want.Tags, ",") {
					t.Errorf("got %+v, want %+v", got, tt.want)
				}
				return
			}
			he, ok := err.(*Error)
			if !ok || he.Name != tt.errName || he.Message != tt.errMsg || he.Status != 400 {
				t.Errorf("error %#v, want %s %q", err, tt.errName, tt.errMsg)
			}
		})
	}
}

func TestBodyReadOnce(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader("payload"))
	c := &Ctx{R: req}
	if string(c.Body()) != "payload" || string(c.Body()) != "payload" {
		t.Error("body not kept after the first read")
	}
	nilBody := &Ctx{R: &http.Request{}}
	if nilBody.Body() != nil {
		t.Error("nil body should read as nil")
	}
}

func TestRemoteIP(t *testing.T) {
	tests := map[string]string{
		"192.0.2.1:1234":    "192.0.2.1",
		"[2001:db8::1]:443": "2001:db8::1",
		"no-port":           "no-port",
		"":                  "",
	}
	for in, want := range tests {
		if got := RemoteIP(&http.Request{RemoteAddr: in}); got != want {
			t.Errorf("RemoteIP(%q) = %q, want %q", in, got, want)
		}
	}
}
