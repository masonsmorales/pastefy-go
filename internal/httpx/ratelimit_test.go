package httpx

import (
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func rlRequest(r *Router, remote, xff string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/x", nil)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func rlRouter(window time.Duration, limit int) *Router {
	r := NewRouter()
	r.Middleware("rl", NewRateLimiter(window, limit).Middleware)
	r.Get("/x", func(c *Ctx) (any, error) { return "ok", nil }, "rl")
	return r
}

func TestRateLimiterHeaders(t *testing.T) {
	r := rlRouter(time.Minute, 3)
	before := time.Now()
	var firstReset string
	// As in the Java server's RequestRateLimiter: remaining counts down to 0 and the request after the last one
	// allowed is refused with 429, with the headers too
	for i, want := range []struct {
		code      int
		remaining string
	}{{200, "2"}, {200, "1"}, {200, "0"}, {429, "0"}, {429, "0"}} {
		w := rlRequest(r, "192.0.2.1:1000", "")
		if w.Code != want.code {
			t.Fatalf("request %d: %d, want %d", i+1, w.Code, want.code)
		}
		h := w.Header()
		if h.Get("X-Rate-Limit-Limit") != "3" || h.Get("X-Rate-Limit-Remaining") != want.remaining {
			t.Errorf("request %d: limit %q remaining %q, want 3 %s", i+1, h.Get("X-Rate-Limit-Limit"), h.Get("X-Rate-Limit-Remaining"), want.remaining)
		}
		reset, err := strconv.ParseInt(h.Get("X-Rate-Limit-Reset"), 10, 64)
		if err != nil || reset < before.Add(time.Minute).Unix()-1 || reset > time.Now().Add(time.Minute).Unix() {
			t.Errorf("request %d: reset %q", i+1, h.Get("X-Rate-Limit-Reset"))
		}
		// The window starts with the first request and refused requests don't move it
		if i == 0 {
			firstReset = h.Get("X-Rate-Limit-Reset")
		} else if h.Get("X-Rate-Limit-Reset") != firstReset {
			t.Errorf("request %d: reset moved from %s to %s", i+1, firstReset, h.Get("X-Rate-Limit-Reset"))
		}
		if want.code == 429 && w.Body.String() != `{"success":false,"exception":"HTTPException","message":"Too many requests. Try again in a few seconds.","error":true,"exists":false}` {
			t.Errorf("over the limit: %s", w.Body.String())
		}
	}
}

func TestRateLimiterMinimums(t *testing.T) {
	// A limit under 1 counts as 1 and a window under 1 ms as 1 ms, as in Java
	rl := NewRateLimiter(0, 0)
	if rl.limit != 1 || rl.window != time.Millisecond {
		t.Errorf("limit %d window %v", rl.limit, rl.window)
	}
}

func TestRateLimiterPurge(t *testing.T) {
	rl := NewRateLimiter(time.Minute, 5)
	r := NewRouter()
	r.Middleware("rl", rl.Middleware)
	r.Get("/x", func(c *Ctx) (any, error) { return "ok", nil }, "rl")
	rlRequest(r, "192.0.2.1:1", "")
	rlRequest(r, "192.0.2.2:1", "")
	rl.purge(time.Now())
	if len(rl.state) != 2 {
		t.Fatalf("purge removed open windows: %d left", len(rl.state))
	}
	rl.purge(time.Now().Add(time.Minute))
	if len(rl.state) != 0 {
		t.Errorf("purge kept ended windows: %d left", len(rl.state))
	}
}

func TestRateLimiterPerClient(t *testing.T) {
	// 192.0.2.1 and 192.0.2.9 are reverse proxies; X-Forwarded-For from anyone else is ignored
	SetTrustedProxies("192.0.2.1,192.0.2.9")
	t.Cleanup(func() { SetTrustedProxies("") })
	r := rlRouter(time.Minute, 1)
	tests := []struct {
		name, remote, xff string
		code              int
	}{
		{"first address", "192.0.2.1:1", "", 200},
		{"same address, other port", "192.0.2.1:2", "", 429},
		{"other address", "192.0.2.2:1", "", 200},
		{"forwarded address counts on its own", "192.0.2.1:3", "198.51.100.7", 200},
		{"same forwarded address from another proxy", "192.0.2.9:1", "198.51.100.7", 429},
		{"other forwarded address", "192.0.2.1:4", "198.51.100.8", 200},
		{"header from an untrusted connection is ignored", "192.0.2.2:2", "198.51.100.99", 429},
	}
	for _, tt := range tests {
		if w := rlRequest(r, tt.remote, tt.xff); w.Code != tt.code {
			t.Errorf("%s: %d, want %d", tt.name, w.Code, tt.code)
		}
	}
}

func TestRateLimiterWindowReset(t *testing.T) {
	const window = 40 * time.Millisecond
	r := rlRouter(window, 2)
	if w := rlRequest(r, "192.0.2.1:1", ""); w.Code != 200 {
		t.Fatalf("first: %d", w.Code)
	}
	if w := rlRequest(r, "192.0.2.1:1", ""); w.Code != 200 {
		t.Fatalf("second: %d", w.Code)
	}
	if w := rlRequest(r, "192.0.2.1:1", ""); w.Code != 429 {
		// Only fails if the machine stalled past the window between requests
		t.Fatalf("third: %d", w.Code)
	}
	time.Sleep(window + 20*time.Millisecond)
	w := rlRequest(r, "192.0.2.1:1", "")
	if w.Code != 200 || w.Header().Get("X-Rate-Limit-Remaining") != "1" {
		t.Errorf("after the window: %d remaining %q", w.Code, w.Header().Get("X-Rate-Limit-Remaining"))
	}
}
