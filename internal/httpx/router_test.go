package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func do(r *Router, method, path, body string) (int, string, http.Header) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	b, _ := io.ReadAll(w.Result().Body)
	return w.Code, string(b), w.Result().Header
}

func TestRouterOrderParamsAndFallThrough(t *testing.T) {
	r := NewRouter()
	r.Middleware("deny", func(c *Ctx) error { return PermissionsDenied() })
	r.Get("/{paste}", func(c *Ctx) (any, error) {
		if c.Param("paste") != "abc" {
			return nil, ErrNext
		}
		return "paste abc", nil
	})
	r.Get("/api/v2/thing/{id}", func(c *Ctx) (any, error) { return map[string]string{"id": c.Param("id")}, nil })
	r.Get("/secret", func(c *Ctx) (any, error) { return "no", nil }, "deny")
	r.Post("/echo", func(c *Ctx) (any, error) {
		var v struct {
			Name string `json:"name"`
		}
		if err := c.Bind(&v); err != nil {
			return nil, err
		}
		c.Status(201)
		return v, nil
	})
	r.Get("/{*:path}", func(c *Ctx) (any, error) { return "spa " + c.Param("path"), nil })

	if code, body, _ := do(r, "GET", "/abc", ""); code != 200 || body != "paste abc" {
		t.Errorf("paste route: %d %s", code, body)
	}
	if _, body, _ := do(r, "GET", "/favicon.ico", ""); body != "spa favicon.ico" {
		t.Errorf("fall through: %s", body)
	}
	if _, body, h := do(r, "GET", "/api/v2/thing/x%2Fy", ""); body != `{"id":"x/y"}` || h.Get("Content-Type") != "application/json" {
		t.Errorf("param: %s", body)
	}
	if code, body, _ := do(r, "GET", "/secret", ""); code != 403 || body != `{"success":false,"exception":"PermissionsDeniedException","message":"Permission denied","error":true,"exists":false}` {
		t.Errorf("middleware: %d %s", code, body)
	}
	if code, body, _ := do(r, "POST", "/echo", `{"name":"n"}`); code != 201 || body != `{"name":"n"}` {
		t.Errorf("bind: %d %s", code, body)
	}
	if code, body, _ := do(r, "POST", "/echo", `{bad`); code != 400 || !strings.Contains(body, "ParseException") {
		t.Errorf("bad json: %d %s", code, body)
	}
	if code, body, _ := do(r, "DELETE", "/nothing", ""); code != 404 || body != "Page not found!" {
		t.Errorf("unmatched: %d %s", code, body)
	}
}

func TestRateLimiter(t *testing.T) {
	r := NewRouter()
	r.Middleware("rl", NewRateLimiter(60e9, 3).Middleware)
	r.Get("/x", func(c *Ctx) (any, error) { return "ok", nil }, "rl")
	codes := []int{}
	for i := 0; i < 4; i++ {
		code, _, _ := do(r, "GET", "/x", "")
		codes = append(codes, code)
	}
	if codes[2] != 200 || codes[3] != 429 {
		t.Errorf("codes %v", codes)
	}
}
