package app

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// bodyOverhead is the room allowed around a paste or file in a request body (the JSON or multipart framing), as in
// the Java server.
const bodyOverhead = 1 << 20

// maxBufferedBody is the largest body read in full before the request takes a request slot. Larger bodies are only
// accepted when a size limit is off, and are read while the request is handled.
const maxBufferedBody = 64 << 20

// serverTimeouts are the connection timeouts of the Java server's Undertow setup.
type serverTimeouts struct {
	// Header is the time allowed for a request's headers to arrive.
	Header time.Duration
	// KeepAlive closes a kept-alive connection with no new request for this long.
	KeepAlive time.Duration
	// Idle closes a connection that sends and receives nothing for this long, mid-request included.
	Idle time.Duration
}

var defaultServerTimeouts = serverTimeouts{Header: 30 * time.Second, KeepAlive: 60 * time.Second, Idle: 5 * time.Minute}

// textBodyCap is the largest request body that isn't multipart: the paste limit plus room for the JSON around it,
// or -1 when PASTEFY_PASTE_MAX_SIZE is 0 (no limit).
func (a *App) textBodyCap() int64 {
	if a.PasteMaxSize > 0 {
		return a.PasteMaxSize + bodyOverhead
	}
	return -1
}

// MaxRequestBodyBytes is the largest request body of any kind the server accepts, or -1 when the text paste limit
// is off: the larger of the text limit and the upload limit, each with room for the framing.
func (a *App) MaxRequestBodyBytes() int64 {
	textCap := a.textBodyCap()
	if textCap < 0 {
		return -1
	}
	var uploadCap int64
	if a.Files != nil && a.Files.Enabled() {
		uploadCap = a.Files.MaxSize() + bodyOverhead
	}
	return max(uploadCap, textCap)
}

// bufferedBodyLimit is how much of a body is read before the request takes a slot for a body limit (see
// MaxRequestBodyBytes): the limit itself, at most maxBufferedBody.
func bufferedBodyLimit(limit int64) int64 {
	if limit < 0 || limit > maxBufferedBody {
		return maxBufferedBody
	}
	return limit
}

// checkBodySize refuses, before the body is read, a request whose Content-Length is over what any paste or upload
// could need (413), and a body without a Content-Length (411) except for the file upload, which reads its body as
// a stream with its own limit. With PASTEFY_PASTE_MAX_SIZE=0 there is no limit here.
func (a *App) checkBodySize(c *httpx.Ctx) bool {
	multipart := strings.HasPrefix(strings.ToLower(c.Header("Content-Type")), "multipart/")
	limit := a.textBodyCap()
	if multipart {
		limit = a.MaxRequestBodyBytes()
	}
	length := c.Header("Content-Length")
	if length == "" {
		if slices.ContainsFunc(c.R.TransferEncoding, func(te string) bool { return strings.Contains(strings.ToLower(te), "chunked") }) &&
			limit >= 0 && c.R.URL.Path != "/api/v2/paste/file" {
			return rejectBody(c, http.StatusLengthRequired, "Send a Content-Length header with this request.")
		}
		return false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(length), 10, 64)
	if err != nil {
		return rejectBody(c, http.StatusBadRequest, "Invalid Content-Length")
	}
	if limit >= 0 && n > limit {
		return rejectBody(c, http.StatusRequestEntityTooLarge, "The request is larger than this server accepts ("+config.HumanSize(limit-bodyOverhead)+").")
	}
	return false
}

// rejectBody answers without reading the body and closes the connection, so the client doesn't send the rest.
func rejectBody(c *httpx.Ctx, status int, message string) bool {
	c.SetHeader("Connection", "close")
	// Fields in the Java server's order
	c.JSON(status, struct {
		Success bool   `json:"success"`
		Error   bool   `json:"error"`
		Message string `json:"message"`
	}{false, true, message})
	return true
}

// bufferBodies reads a request's body in full before passing the request on, so a client that sends its headers and
// then stalls waits here instead of in one of the limited request slots (see limitConcurrency). Bodies up to the
// largest the server accepts (limit(), see MaxRequestBodyBytes) are read, at most maxBufferedBody. A body with a
// larger Content-Length is passed on unread: the server refuses it with 413 unless a limit is off, and then it is
// read while it's handled. A body without a Content-Length is read up to the same amount and the rest, if any, is
// read while it's handled.
func bufferBodies(limit func() int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
			next.ServeHTTP(w, r)
			return
		}
		buffered := bufferedBodyLimit(limit())
		if r.ContentLength > buffered {
			next.ServeHTTP(w, r)
			return
		}
		want := buffered
		if r.ContentLength > 0 {
			want = r.ContentLength
		}
		var buf bytes.Buffer
		n, err := io.CopyN(&buf, r.Body, want)
		switch {
		case err == io.EOF && r.ContentLength < 0:
			// The whole chunked body is here
		case err != nil:
			// The client went away, sent less than it announced or stalled until the connection was closed
			return
		case r.ContentLength < 0 && n == want:
			// A chunked body larger than what is read first: the rest is read while the request is handled
			r.Body = &bufferedBody{Reader: io.MultiReader(&buf, r.Body), Closer: r.Body}
			next.ServeHTTP(w, r)
			return
		}
		r.Body = &bufferedBody{Reader: &buf, Closer: r.Body}
		next.ServeHTTP(w, r)
	})
}

type bufferedBody struct {
	io.Reader
	io.Closer
}

// idleListener closes connections that send and receive nothing for timeout (see idleConn).
type idleListener struct {
	net.Listener
	timeout time.Duration
}

func (l idleListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return newIdleConn(c, l.timeout), nil
}

// idleConn is a connection that is closed once it has sent and received nothing for timeout, whatever state the
// request is in, like Undertow's IDLE_TIMEOUT in the Java server. Each byte read or written counts as activity, so
// a long upload or download that keeps moving is never cut off. It leaves the server's own read and write deadlines
// (ReadHeaderTimeout, IdleTimeout) alone.
type idleConn struct {
	net.Conn
	timeout time.Duration
	last    atomic.Int64 // UnixNano of the last byte read or written
	timer   *time.Timer
	once    sync.Once
	closed  atomic.Bool
}

// idleWriteChunk splits large writes so that a slow reader that still takes bytes counts as active.
const idleWriteChunk = 64 << 10

func newIdleConn(c net.Conn, timeout time.Duration) *idleConn {
	ic := &idleConn{Conn: c, timeout: timeout}
	ic.last.Store(time.Now().UnixNano())
	ic.timer = time.AfterFunc(timeout, ic.check)
	return ic
}

func (c *idleConn) check() {
	if c.closed.Load() {
		return
	}
	idle := time.Since(time.Unix(0, c.last.Load()))
	if idle >= c.timeout {
		c.Close()
		return
	}
	c.timer.Reset(c.timeout - idle)
}

func (c *idleConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *idleConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), idleWriteChunk)]
		n, err := c.Conn.Write(chunk)
		written += n
		if n > 0 {
			c.last.Store(time.Now().UnixNano())
		}
		if err != nil {
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}

func (c *idleConn) Close() error {
	var err error
	c.once.Do(func() {
		c.closed.Store(true)
		c.timer.Stop()
		err = c.Conn.Close()
	})
	return err
}

// httpServer is the HTTP server with the Java server's limits: bodies are read before a request takes one of the
// MaxConcurrentRequests slots, and the connection timeouts in t apply.
func (a *App) httpServer(t serverTimeouts) *http.Server {
	return &http.Server{
		Handler:           bufferBodies(a.MaxRequestBodyBytes, limitConcurrency(a.MaxConcurrentRequests(), a.Router)),
		ReadHeaderTimeout: t.Header,
		IdleTimeout:       t.KeepAlive,
	}
}
