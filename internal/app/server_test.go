package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/files"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// serverApp is an App with the server's middleware and a few routes: POST /echo answers the body's length, GET /ping
// answers pong and GET /slow sends ten bytes 100 ms apart.
func serverApp(t *testing.T, pasteMax, uploadMax int64, settings map[string]string) *App {
	t.Helper()
	cfg := config.New()
	for k, v := range settings {
		cfg.Set(k, v)
	}
	a := &App{Cfg: cfg, Router: httpx.NewRouter(), Files: files.New(filepath.Join(t.TempDir(), "uploads"), uploadMax), PasteMaxSize: pasteMax}
	a.SetupMiddleware()
	echo := func(c *httpx.Ctx) (any, error) { return strconv.Itoa(len(c.Body())), nil }
	a.Router.Post("/echo", echo)
	a.Router.Post("/api/v2/paste/file", echo)
	a.Router.Get("/ping", func(c *httpx.Ctx) (any, error) { return "pong", nil })
	a.Router.Get("/slow", func(c *httpx.Ctx) (any, error) {
		c.MarkWritten()
		c.W.WriteHeader(200)
		for i := 0; i < 10; i++ {
			c.W.Write([]byte("x"))
			c.W.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		return nil, nil
	})
	return a
}

// startServer serves h on a local port with the idle timeout and returns the address.
func startServer(t *testing.T, srv *http.Server, idle time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(idleListener{Listener: ln, timeout: idle})
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func dial(t *testing.T, addr, send string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if send != "" {
		if _, err := io.WriteString(c, send); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// waitClosed reads until the server closes the connection and returns how long that took.
func waitClosed(t *testing.T, c net.Conn, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	c.SetReadDeadline(start.Add(within))
	_, err := io.Copy(io.Discard, c)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("connection still open after %v", within)
	}
	return time.Since(start)
}

func get(addr, path string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get("http://" + addr + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func TestMaxRequestBodyBytes(t *testing.T) {
	const mb = 1 << 20
	tests := []struct {
		name              string
		paste, upload     int64
		text, all, buffer int64
	}{
		{"defaults", 10 * mb, 10 * mb, 11 * mb, 11 * mb, 11 * mb},
		{"larger uploads", 10 * mb, 50 * mb, 11 * mb, 51 * mb, 51 * mb},
		{"larger pastes", 20 * mb, 10 * mb, 21 * mb, 21 * mb, 21 * mb},
		{"uploads off", 10 * mb, 0, 11 * mb, 11 * mb, 11 * mb},
		{"uploads over 63 MB are read while handled", 10 * mb, 100 * mb, 11 * mb, 101 * mb, 64 * mb},
		{"paste limit off: no limit", 0, 10 * mb, -1, -1, 64 * mb},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &App{Files: files.New(t.TempDir(), tt.upload), PasteMaxSize: tt.paste}
			if got := a.textBodyCap(); got != tt.text {
				t.Errorf("text cap %d, want %d", got, tt.text)
			}
			if got := a.MaxRequestBodyBytes(); got != tt.all {
				t.Errorf("max body %d, want %d", got, tt.all)
			}
			if got := bufferedBodyLimit(a.MaxRequestBodyBytes()); got != tt.buffer {
				t.Errorf("buffered %d, want %d", got, tt.buffer)
			}
		})
	}
}

func TestCheckBodySize(t *testing.T) {
	const mb = 1 << 20
	type req struct {
		path, contentType, length string
		chunked                   bool
	}
	tests := []struct {
		name          string
		paste, upload int64
		req           req
		code          int
		message       string
	}{
		{"no body", 10 * mb, 10 * mb, req{"/echo", "", "", false}, 200, ""},
		{"JSON at the limit", 10 * mb, 10 * mb, req{"/echo", "application/json", strconv.Itoa(11 * mb), false}, 200, ""},
		{"JSON over the limit", 10 * mb, 10 * mb, req{"/echo", "application/json", strconv.Itoa(11*mb + 1), false}, 413, "The request is larger than this server accepts (10 MB)."},
		{"JSON can't use the upload limit", 10 * mb, 50 * mb, req{"/echo", "application/json", strconv.Itoa(20 * mb), false}, 413, "The request is larger than this server accepts (10 MB)."},
		{"multipart under the upload limit", 10 * mb, 50 * mb, req{"/echo", "multipart/form-data; boundary=x", strconv.Itoa(20 * mb), false}, 200, ""},
		{"multipart over the upload limit", 10 * mb, 50 * mb, req{"/api/v2/paste/file", "Multipart/form-data; boundary=x", strconv.Itoa(52 * mb), false}, 413, "The request is larger than this server accepts (50 MB)."},
		{"multipart uses the larger paste limit", 20 * mb, 10 * mb, req{"/echo", "multipart/form-data; boundary=x", strconv.Itoa(22 * mb), false}, 413, "The request is larger than this server accepts (20 MB)."},
		{"chunked JSON needs a length", 10 * mb, 10 * mb, req{"/echo", "application/json", "", true}, 411, "Send a Content-Length header with this request."},
		{"chunked multipart needs a length", 10 * mb, 10 * mb, req{"/echo", "multipart/form-data; boundary=x", "", true}, 411, "Send a Content-Length header with this request."},
		{"the file upload may stream", 10 * mb, 10 * mb, req{"/api/v2/paste/file", "multipart/form-data; boundary=x", "", true}, 200, ""},
		{"bad Content-Length", 10 * mb, 10 * mb, req{"/echo", "application/json", "ten", false}, 400, "Invalid Content-Length"},
		{"paste limit off: no size limit", 0, 10 * mb, req{"/echo", "application/json", strconv.Itoa(500 * mb), false}, 200, ""},
		{"paste limit off: chunked is fine", 0, 10 * mb, req{"/echo", "application/json", "", true}, 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := serverApp(t, tt.paste, tt.upload, nil)
			r := httptest.NewRequest("POST", tt.req.path, strings.NewReader(""))
			r.ContentLength = 0
			if tt.req.contentType != "" {
				r.Header.Set("Content-Type", tt.req.contentType)
			}
			if tt.req.length != "" {
				r.Header.Set("Content-Length", tt.req.length)
			}
			if tt.req.chunked {
				r.ContentLength = -1
				r.TransferEncoding = []string{"chunked"}
			}
			w := httptest.NewRecorder()
			a.Router.ServeHTTP(w, r)
			if w.Code != tt.code {
				t.Fatalf("status %d, want %d (%s)", w.Code, tt.code, w.Body.String())
			}
			if tt.code == 200 {
				return
			}
			want := fmt.Sprintf(`{"success":false,"error":true,"message":%q}`, tt.message)
			if w.Body.String() != want {
				t.Errorf("body %s, want %s", w.Body.String(), want)
			}
			if w.Header().Get("Connection") != "close" || w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("headers %v", w.Header())
			}
		})
	}
}

func TestBufferBodies(t *testing.T) {
	var buffered bool
	var got string
	called := false
	h := bufferBodies(func() int64 { return 10 }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, buffered = r.Body.(*bufferedBody)
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	}))
	run := func(r *http.Request) {
		called, buffered, got = false, false, ""
		h.ServeHTTP(httptest.NewRecorder(), r)
	}

	// A body up to the limit is read first
	run(httptest.NewRequest("POST", "/", strings.NewReader("hello")))
	if !called || !buffered || got != "hello" {
		t.Errorf("small body: called %v buffered %v %q", called, buffered, got)
	}
	// A body with a larger Content-Length is passed on unread
	run(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("a", 25))))
	if !called || buffered || got != strings.Repeat("a", 25) {
		t.Errorf("large body: called %v buffered %v %q", called, buffered, got)
	}
	// A chunked body is read up to the limit, and the rest while it's handled
	r := httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("b", 25)))
	r.ContentLength = -1
	run(r)
	if !called || !buffered || got != strings.Repeat("b", 25) {
		t.Errorf("long chunked body: called %v buffered %v %q", called, buffered, got)
	}
	r = httptest.NewRequest("POST", "/", strings.NewReader("short"))
	r.ContentLength = -1
	run(r)
	if !called || !buffered || got != "short" {
		t.Errorf("short chunked body: called %v buffered %v %q", called, buffered, got)
	}
	// A body that ends before its Content-Length never reaches the handler
	r = httptest.NewRequest("POST", "/", strings.NewReader("abc"))
	r.ContentLength = 8
	run(r)
	if called {
		t.Error("handler called for a cut-off body")
	}
	// No body
	run(httptest.NewRequest("GET", "/", nil))
	if !called || buffered {
		t.Errorf("no body: called %v buffered %v", called, buffered)
	}
}

func TestStalledBodiesDontTakeRequestSlots(t *testing.T) {
	a := serverApp(t, 10<<20, 10<<20, map[string]string{"http.server.min.threads": "2", "http.server.min.maxthreads": "2"})
	n := a.MaxConcurrentRequests()
	if n != 2 {
		t.Fatalf("request limit %d, want 2", n)
	}
	stall := func(addr string, chunked bool) {
		if chunked {
			dial(t, addr, "POST /api/v2/paste/file HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=x\r\nTransfer-Encoding: chunked\r\n\r\n64\r\n0123456789")
			return
		}
		dial(t, addr, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n0123456789")
	}

	t.Run("before: stalled bodies used up every slot", func(t *testing.T) {
		addr := startServer(t, &http.Server{Handler: limitConcurrency(n, a.Router)}, time.Hour)
		for i := 0; i < n; i++ {
			stall(addr, false)
		}
		time.Sleep(100 * time.Millisecond)
		if _, err := get(addr, "/ping", 300*time.Millisecond); err == nil {
			t.Fatal("expected the server to be stuck without body buffering")
		}
	})

	t.Run("now: other requests are answered", func(t *testing.T) {
		addr := startServer(t, a.httpServer(serverTimeouts{Header: time.Minute, KeepAlive: time.Minute, Idle: time.Hour}), time.Hour)
		for i := 0; i < n; i++ {
			stall(addr, false)
			stall(addr, true)
		}
		time.Sleep(100 * time.Millisecond)
		for i := 0; i < 3*n; i++ {
			if body, err := get(addr, "/ping", 5*time.Second); err != nil || body != "pong" {
				t.Fatalf("ping %d: %q %v", i, body, err)
			}
		}
		// A complete body still reaches its handler
		resp, err := http.Post("http://"+addr+"/echo", "application/json", strings.NewReader(`{"content":"hello"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "19" {
			t.Errorf("echo: %q", b)
		}
	})
}

func TestLargeBodyRefusedUnread(t *testing.T) {
	a := serverApp(t, 1<<20, 1<<20, nil)
	addr := startServer(t, a.httpServer(defaultServerTimeouts), time.Hour)
	// The body is never sent: the answer comes from the headers alone
	c := dial(t, addr, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 50000000\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 413 || !strings.Contains(string(b), "The request is larger than this server accepts (1 MB).") || !resp.Close {
		t.Errorf("%d close=%v %s", resp.StatusCode, resp.Close, b)
	}
	// Chunked JSON gets 411
	c = dial(t, addr, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err = http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 411 {
		t.Errorf("chunked: %d", resp.StatusCode)
	}
}

func TestConnectionTimeouts(t *testing.T) {
	a := serverApp(t, 10<<20, 10<<20, nil)
	// Each timeout is different, so the test shows which one closed the connection
	const idle = 700 * time.Millisecond
	addr := startServer(t, a.httpServer(serverTimeouts{Header: 200 * time.Millisecond, KeepAlive: 300 * time.Millisecond, Idle: idle}), idle)

	t.Run("stalled mid-body", func(t *testing.T) {
		c := dial(t, addr, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n0123456789")
		if took := waitClosed(t, c, 5*time.Second); took < idle-100*time.Millisecond {
			t.Errorf("closed after %v, before the idle timeout", took)
		}
	})

	t.Run("headers too slow", func(t *testing.T) {
		c := dial(t, addr, "GET /ping HTTP/1.1\r\nHost: x\r\n")
		if took := waitClosed(t, c, 5*time.Second); took >= idle-100*time.Millisecond {
			t.Errorf("closed after %v, by the idle timeout rather than the header timeout", took)
		}
	})

	t.Run("kept-alive connection with no new request", func(t *testing.T) {
		c := dial(t, addr, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || resp.Close {
			t.Fatalf("first request: %d close=%v", resp.StatusCode, resp.Close)
		}
		start := time.Now()
		c.SetReadDeadline(start.Add(5 * time.Second))
		if _, err := br.ReadByte(); err == nil || os.IsTimeout(err) {
			t.Fatalf("connection not closed: %v", err)
		}
		if took := time.Since(start); took >= idle-100*time.Millisecond {
			t.Errorf("closed after %v, by the idle timeout rather than the keep-alive timeout", took)
		}
	})

	t.Run("a slow upload that keeps sending is not cut off", func(t *testing.T) {
		c := dial(t, addr, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n")
		// 10 bytes 150 ms apart: 1.5 s in all, longer than every timeout
		for i := 0; i < 10; i++ {
			time.Sleep(150 * time.Millisecond)
			if _, err := c.Write([]byte("x")); err != nil {
				t.Fatalf("byte %d: %v", i, err)
			}
		}
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(b) != "10" {
			t.Errorf("%d %q", resp.StatusCode, b)
		}
	})

	t.Run("a slow download that keeps sending is not cut off", func(t *testing.T) {
		body, err := get(addr, "/slow", 5*time.Second)
		if err != nil || body != "xxxxxxxxxx" {
			t.Errorf("%q %v", body, err)
		}
	})
}

func TestServerDefaults(t *testing.T) {
	// The Java server's Undertow settings (BufferedUndertowServer)
	if defaultServerTimeouts != (serverTimeouts{Header: 30 * time.Second, KeepAlive: 60 * time.Second, Idle: 5 * time.Minute}) {
		t.Errorf("timeouts %+v", defaultServerTimeouts)
	}
	if maxBufferedBody != 64<<20 || bodyOverhead != 1<<20 {
		t.Errorf("buffered %d overhead %d", maxBufferedBody, bodyOverhead)
	}
	srv := serverApp(t, 10<<20, 10<<20, nil).httpServer(defaultServerTimeouts)
	if srv.ReadHeaderTimeout != 30*time.Second || srv.IdleTimeout != 60*time.Second || srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Errorf("server timeouts: header %v idle %v read %v write %v", srv.ReadHeaderTimeout, srv.IdleTimeout, srv.ReadTimeout, srv.WriteTimeout)
	}
}

func TestIdleConnClose(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	c := newIdleConn(server, time.Hour)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	// A second close (the timer's or the server's) is a no-op
	if err := c.Close(); err != nil {
		t.Errorf("second close: %v", err)
	}
	c.check()
}
