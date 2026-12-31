package pastes

// Tests of the Dec 31 fixes mirrored from the Java fork (4eb4c26, b1449ba): the 2038 expiry limit on MySQL and
// MariaDB, removing an expiry with "expire_at": "", no Private pastes or files from signed-out visitors, keys without
// pastes:read reading like a signed-out visitor, tag counts after edits and deletes, and PASTEFY_PASTE_MAX_SIZE.

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

const after2038 = "The expiry can't be later than January 18, 2038 on this server's database"

func TestSetExpireAt2038(t *testing.T) {
	cases := []struct {
		driver, value string
		wantErr       string
	}{
		{"mysql", "2038-01-19T03:14:07Z", ""},
		{"mysql", "2038-01-19T03:14:08Z", after2038},
		{"mysql", "2038-01-18T19:14:08-08:00", after2038},
		{"mysql", "2100-01-01T00:00:00Z", after2038},
		{"mysql", "not a time at all", "Invalid expiry time. Use ISO-8601, for example 2026-12-30T02:00:00Z"},
		{"sqlite", "2038-01-19T03:14:08Z", ""},
		{"sqlite", "2100-01-01T00:00:00Z", ""},
	}
	for _, c := range cases {
		a := &app.App{DB: &store.DB{Driver: c.driver}}
		p := store.NewPaste()
		err := setExpireAt(a, p, c.value)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if c.wantErr == "" && (err != nil || p.ExpireAt == nil) {
			t.Errorf("%s %s: %v", c.driver, c.value, err)
		}
		if c.wantErr != "" && (!strings.HasSuffix(got, c.wantErr) || p.ExpireAt != nil) {
			t.Errorf("%s %s: got %q, want %q", c.driver, c.value, got, c.wantErr)
		}
	}
}

// serve runs one request on the router in this goroutine (so a test may change the app between requests).
func (ts *testServer) serve(method, path, user string, body []byte, contentType string) result {
	ts.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+ts.keys[user])
	}
	w := httptest.NewRecorder()
	ts.a.Router.ServeHTTP(w, req)
	b, _ := io.ReadAll(w.Result().Body)
	return result{w.Code, w.Result().Header, b}
}

// TestExpiryAfter2038 refuses a 2038+ expiry on create, edit and upload when the database is MySQL or MariaDB
// (requests run with the driver name switched; they are refused before anything is written), and accepts it on
// SQLite.
func TestExpiryAfter2038(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	id := ts.create(u, map[string]any{"content": "x"})
	late, early := "2040-05-06T07:08:09Z", "2037-05-06T07:08:09Z"
	upload := func(expiry string) ([]byte, string) {
		return multipartBody([]string{"expire_at", expiry}, formFile{"file", "a.txt", "text/plain", []byte("abc")})
	}
	requests := []struct {
		name, method, path string
		body               func(expiry string) ([]byte, string)
	}{
		{"create", "POST", "/api/v2/paste", func(e string) ([]byte, string) {
			return []byte(`{"content":"x","expire_at":"` + e + `"}`), "application/json"
		}},
		{"edit", "PUT", "/api/v2/paste/" + id, func(e string) ([]byte, string) {
			return []byte(`{"expire_at":"` + e + `"}`), "application/json"
		}},
		{"upload", "POST", "/api/v2/paste/file", upload},
	}
	driver := ts.a.DB.Driver
	for _, rq := range requests {
		for _, c := range []struct {
			driver, expiry string
			status         int
		}{{"mysql", late, 400}, {"sqlite", late, 200}, {"mysql", early, 200}} {
			if c.driver == "mysql" && c.status == 200 && driver != "mysql" {
				continue // the request would write with the wrong driver name
			}
			if c.driver == "sqlite" && driver == "mysql" {
				continue
			}
			body, ct := rq.body(c.expiry)
			ts.a.DB.Driver = c.driver
			r := ts.serve(rq.method, rq.path, u, body, ct)
			ts.a.DB.Driver = driver
			if r.status != c.status {
				t.Errorf("%s with %s on %s: %d %s, want %d", rq.name, c.expiry, c.driver, r.status, r.body, c.status)
				continue
			}
			if c.status == 400 {
				expect(t, rq.name+" message", r.json(t)["message"], after2038)
			}
		}
	}
	expect(t, "edit kept the paste's expiry from SQLite", ts.a.Store.PasteByKey(id).ExpireAt != nil, driver != "mysql")
}

// TestEditClearsExpiry: "expire_at": "" (or only spaces) removes the expiry; leaving the field out or sending null
// keeps it.
func TestEditClearsExpiry(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	steps := []struct {
		name, body string
		want       any
	}{
		{"set", `{"expire_at":"2031-01-02T03:04:05Z"}`, "2031-01-02T03:04:05Z"},
		{"field left out keeps it", `{"title":"t"}`, "2031-01-02T03:04:05Z"},
		{"null keeps it", `{"expire_at":null}`, "2031-01-02T03:04:05Z"},
		{"too short to be a time is ignored", `{"expire_at":"2031"}`, "2031-01-02T03:04:05Z"},
		{"empty removes it", `{"expire_at":""}`, nil},
		{"set again", `{"expire_at":"2032-01-02T03:04:05Z"}`, "2032-01-02T03:04:05Z"},
		{"spaces remove it too", `{"expire_at":"  \t"}`, nil},
	}
	id := ts.create(u, map[string]any{"content": "x"})
	for _, s := range steps {
		r := ts.do("PUT", "/api/v2/paste/"+id, u, s.body)
		if r.status != 200 {
			t.Fatalf("%s: %d %s", s.name, r.status, r.body)
		}
		expect(t, s.name, pasteOf(t, ts.do("GET", "/api/v2/paste/"+id, u, nil))["expire_at"], s.want)
	}
	expect(t, "stored without expiry", ts.a.Store.PasteByKey(id).ExpireAt == nil, true)
}

// TestSignedOutPrivateRefused: a paste or file with no owner can't be Private, since nobody could open it.
func TestSignedOutPrivateRefused(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	cases := []struct {
		name, user, visibility string
		status                 int
		msg                    string
	}{
		{"signed-out private paste", "", "PRIVATE", 400, "Sign in to make a private paste, or choose Unlisted to share it by link"},
		{"signed-out unlisted paste", "", "UNLISTED", 200, ""},
		{"signed-out public paste", "", "PUBLIC", 200, ""},
		{"signed-in private paste", u, "PRIVATE", 200, ""},
	}
	for _, c := range cases {
		r := ts.do("POST", "/api/v2/paste", c.user, map[string]any{"content": "x", "visibility": c.visibility})
		expect(t, c.name, r.status, c.status)
		if c.msg != "" {
			expect(t, c.name+" message", r.json(t)["message"], c.msg)
		}
	}
	files := []struct {
		name, user, visibility string
		status                 int
		msg                    string
	}{
		{"signed-out private file", "", "PRIVATE", 400, "Sign in to upload a private file, or choose Unlisted to share it by link"},
		{"signed-out private file, any case", "", " private ", 400, "Sign in to upload a private file, or choose Unlisted to share it by link"},
		{"signed-out unlisted file", "", "UNLISTED", 200, ""},
		{"signed-in private file", u, "PRIVATE", 200, ""},
	}
	for _, c := range files {
		r := ts.upload(c.user, []string{"visibility", c.visibility}, formFile{"file", "a.txt", "text/plain", []byte("abc")})
		expect(t, c.name, r.status, c.status)
		if c.msg != "" {
			expect(t, c.name+" message", r.json(t)["message"], c.msg)
		}
	}
	// curl -F has no visibility field: its pastes are always Public
	body, ct := multipartBody([]string{"visibility", "PRIVATE"})
	r := ts.do("POST", "/", "", body, "Content-Type", ct)
	key := strings.TrimSpace(string(r.body))
	key = key[len(key)-8:]
	expect(t, "form data has no visibility", ts.a.Store.PasteByKey(key).GetVisibility(), "PUBLIC")
	expect(t, "no private paste without owner", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_pastes` WHERE `user_id` IS NULL AND `visibility` = ?", "PRIVATE"), 0)
}

// TestKeyWithoutPastesRead: an access token without pastes:read reads pastes, raw text and files like a signed-out
// visitor; with the scope it reads as its owner.
func TestKeyWithoutPastesRead(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	token := func(name, scopes string) {
		k := store.NewAuthKey(u, store.AuthKeyAccessToken)
		k.Scopes = &scopes
		if err := ts.a.Store.SaveAuthKey(k); err != nil {
			t.Fatal(err)
		}
		ts.keys[name] = *k.Key
	}
	token("noread", `["pastes:create","folders:read"]`)
	token("read", `["pastes:read"]`)
	token("group", `["pastes"]`)
	priv := ts.create(u, map[string]any{"content": "secret", "visibility": "PRIVATE"})
	pub := ts.create(u, map[string]any{"content": "open"})
	file := pasteOf(t, ts.upload(u, []string{"visibility", "PRIVATE"}, formFile{"file", "s.txt", "text/plain", []byte("file secret")}))["id"].(string)

	paths := []string{"/api/v2/paste/" + priv, "/" + priv + "/raw", "/api/v2/paste/" + file + "/file", "/" + file + "/raw"}
	cases := []struct {
		key    string
		status int
	}{{"", 403}, {"noread", 403}, {"read", 200}, {"group", 200}, {u, 200}}
	for _, path := range paths {
		for _, c := range cases {
			r := ts.do("GET", path, c.key, nil)
			if r.status != c.status {
				t.Errorf("GET %s with key %q: %d, want %d", path, c.key, r.status, c.status)
			}
			if c.status == 403 && !strings.Contains(string(r.body), "PastePrivateException") {
				t.Errorf("GET %s with key %q: %s", path, c.key, r.body)
			}
		}
	}
	// A public paste is still readable, but not as the owner: no "starred"
	p := pasteOf(t, ts.do("GET", "/api/v2/paste/"+pub, "noread", nil))
	_, starred := p["starred"]
	expect(t, "public paste with key without pastes:read", sp(p["content"], starred), "open false")
	p = pasteOf(t, ts.do("GET", "/api/v2/paste/"+pub, "read", nil))
	_, starred = p["starred"]
	expect(t, "public paste with pastes:read", sp(p["content"], starred), "open true")
}

// TestTagCountsAfterEditAndDelete: removing a tag in the editor and deleting a paste update the tags' paste counts.
func TestTagCountsAfterEditAndDelete(t *testing.T) {
	ts := newTestServer(t)
	u := ts.user("alice", store.UserTypeUser)
	count := func(tag string) int {
		tl := ts.a.Store.TagByName(tag)
		if tl == nil {
			return -1
		}
		return store.Deref(tl.PasteCount)
	}
	one := ts.create(u, map[string]any{"content": "1", "tags": []string{"go", "java", "sql"}})
	two := ts.create(u, map[string]any{"content": "2", "tags": []string{"go"}})
	steps := []struct {
		name          string
		do            func()
		go_, java, sq int
	}{
		{"created", func() {}, 2, 1, 1},
		{"edit removes java", func() { ts.do("PUT", "/api/v2/paste/"+one, u, map[string]any{"tags": []string{"go", "sql"}}) }, 2, 0, 1},
		{"edit adds java back", func() { ts.do("PUT", "/api/v2/paste/"+one, u, map[string]any{"tags": []string{"go", "sql", "java"}}) }, 2, 1, 1},
		{"edit without tags keeps them", func() { ts.do("PUT", "/api/v2/paste/"+one, u, map[string]any{"title": "t"}) }, 2, 1, 1},
		{"delete paste one", func() { ts.do("DELETE", "/api/v2/paste/"+one, u, nil) }, 1, 0, 0},
		{"delete paste two", func() { ts.do("DELETE", "/api/v2/paste/"+two, u, nil) }, 0, 0, 0},
	}
	for _, s := range steps {
		s.do()
		expect(t, s.name, sp(count("go"), count("java"), count("sql")), sp(s.go_, s.java, s.sq))
	}
}

// rawRequest sends a hand-written request and returns the status, whether the server closes the connection, and the
// body of the answer.
func rawRequest(t *testing.T, base, request string) (int, bool, string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, request)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Close, string(b)
}

// TestPasteMaxSize: PASTEFY_PASTE_MAX_SIZE limits a text paste's UTF-8 bytes on create, edit and curl -F uploads
// (413); larger request bodies are refused before they're read (413), and a chunked JSON body is refused (411).
func TestPasteMaxSize(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_PASTE_MAX_SIZE=1KB", "PASTEFY_UPLOAD_MAX_SIZE=2MB")
	u := ts.user("alice", store.UserTypeUser)
	id := ts.create(u, map[string]any{"content": "small"})
	const tooLarge = "The paste is larger than this server's limit of 1 KB."
	euro := strings.Repeat("€", 342) // 342 characters, 1026 UTF-8 bytes
	contents := []struct {
		name, content string
		status        int
	}{
		{"exactly the limit", strings.Repeat("a", 1024), 200},
		{"one byte over", strings.Repeat("a", 1025), 413},
		{"counted in UTF-8 bytes", euro, 413},
		{"multi-byte within the limit", strings.Repeat("€", 341), 200},
	}
	for _, c := range contents {
		for _, rq := range []struct{ method, path string }{{"POST", "/api/v2/paste"}, {"PUT", "/api/v2/paste/" + id}} {
			r := ts.do(rq.method, rq.path, u, map[string]any{"content": c.content})
			expect(t, rq.method+" "+c.name, r.status, c.status)
			if c.status == 413 {
				expect(t, rq.method+" "+c.name+" message", r.json(t)["message"], tooLarge)
			}
		}
		body, ct := multipartBody(nil, formFile{"f", "a.txt", "", []byte(c.content)})
		r := ts.do("POST", "/", "", body, "Content-Type", ct)
		expect(t, "curl -F "+c.name, r.status, c.status)
		if c.status == 413 {
			expect(t, "curl -F "+c.name+" message", r.json(t)["message"], tooLarge)
		}
	}
	// A multi-paste counts its stored JSON
	body, ct := multipartBody(nil, formFile{"f", "a", "", []byte(strings.Repeat("a", 480))}, formFile{"g", "b", "", []byte(strings.Repeat("b", 480))})
	expect(t, "multi-paste under the limit", ts.do("POST", "/", "", body, "Content-Type", ct).status, 200)
	body, ct = multipartBody(nil, formFile{"f", "a", "", []byte(strings.Repeat("a", 512))}, formFile{"g", "b", "", []byte(strings.Repeat("b", 512))})
	expect(t, "multi-paste over the limit with its JSON", ts.do("POST", "/", "", body, "Content-Type", ct).status, 413)
	expect(t, "nothing over the limit was stored", ts.a.DB.Count("SELECT COUNT(*) FROM `pastefy_pastes` WHERE `length` > 1024"), 0)

	auth := "Authorization: Bearer " + ts.keys[u] + "\r\n"
	headers := []struct {
		name, request string
		status        int
		msg           string
	}{
		{"JSON body over the paste limit plus 1 MB", "POST /api/v2/paste HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(1<<20+1025) + "\r\n\r\n{",
			413, "The request is larger than this server accepts (1 KB)."},
		{"edit body over the limit", "PUT /api/v2/paste/" + id + " HTTP/1.1\r\nHost: x\r\n" + auth + "Content-Type: application/json\r\nContent-Length: 50000000\r\n\r\n{",
			413, "The request is larger than this server accepts (1 KB)."},
		{"multipart body over the upload limit plus 1 MB", "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=xyz\r\nContent-Length: " + strconv.Itoa(3<<20+1) + "\r\n\r\n--xyz",
			413, "The request is larger than this server accepts (2 MB)."},
		{"chunked JSON", "POST /api/v2/paste HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n",
			411, "Send a Content-Length header with this request."},
		{"chunked curl -F", "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=xyz\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
			411, "Send a Content-Length header with this request."},
		{"chunked edit", "PUT /api/v2/paste/" + id + " HTTP/1.1\r\nHost: x\r\n" + auth + "Content-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n",
			411, "Send a Content-Length header with this request."},
		{"JSON body within the paste limit plus 1 MB", "POST /api/v2/paste HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 15\r\n\r\n{\"content\":\"a\"}",
			200, ""},
	}
	for _, h := range headers {
		status, closed, b := rawRequest(t, ts.srv.URL, h.request)
		if status != h.status {
			t.Errorf("%s: %d %s, want %d", h.name, status, b, h.status)
			continue
		}
		if h.msg != "" {
			expect(t, h.name+" body", b, `{"success":false,"error":true,"message":"`+h.msg+`"}`)
			expect(t, h.name+" closes the connection", closed, true)
		}
	}
	// A chunked file upload still streams
	body, ct = multipartBody(nil, formFile{"file", "a.txt", "text/plain", []byte("abc")})
	req := "POST /api/v2/paste/file HTTP/1.1\r\nHost: x\r\nContent-Type: " + ct + "\r\nTransfer-Encoding: chunked\r\n\r\n" + strconv.FormatInt(int64(len(body)), 16) + "\r\n" + string(body) + "\r\n0\r\n\r\n"
	if status, _, b := rawRequest(t, ts.srv.URL, req); status != 200 {
		t.Errorf("chunked upload: %d %s", status, b)
	}
}

// TestPasteMaxSizeOff: PASTEFY_PASTE_MAX_SIZE=0 means no limit, as before 7.0.0.
func TestPasteMaxSizeOff(t *testing.T) {
	ts := newTestServer(t, "PASTEFY_PASTE_MAX_SIZE=0")
	big := strings.Repeat("a", 11<<20)
	r := ts.do("POST", "/api/v2/paste", "", map[string]any{"content": big})
	expect(t, "11 MB paste with no limit", r.status, 200)
	status, _, b := rawRequest(t, ts.srv.URL, "POST /api/v2/paste HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n10\r\n{\"content\":\"ab\"}\r\n0\r\n\r\n")
	expect(t, "chunked JSON with no limit", sp(status, strings.Contains(b, `"success":true`)), "200 true")
}

// TestPasteMaxSizeDefault: the default limit is 10 MB.
func TestPasteMaxSizeDefault(t *testing.T) {
	ts := newTestServer(t)
	expect(t, "default limit", ts.a.PasteMaxSize, int64(10<<20))
	r := ts.do("POST", "/api/v2/paste", "", map[string]any{"content": strings.Repeat("a", 10<<20+1)})
	expect(t, "over 10 MB", sp(r.status, r.json(t)["message"]), "413 The paste is larger than this server's limit of 10 MB.")
}
