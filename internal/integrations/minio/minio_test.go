package minio

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// fakeS3 keeps objects in memory and answers path-style PUT, GET and DELETE requests.
type fakeS3 struct {
	*httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	headers map[string]http.Header
}

// decodeAWSChunked reads a body sent with Content-Encoding: aws-chunked.
func decodeAWSChunked(b []byte) []byte {
	var out bytes.Buffer
	r := bufio.NewReader(bytes.NewReader(b))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return out.Bytes()
		}
		size, _ := strconv.ParseInt(strings.SplitN(strings.TrimSpace(line), ";", 2)[0], 16, 64)
		if size == 0 {
			return out.Bytes()
		}
		chunk := make([]byte, size)
		io.ReadFull(r, chunk)
		out.Write(chunk)
		r.ReadString('\n')
	}
}

func newFakeS3(t *testing.T) *fakeS3 {
	f := &fakeS3{objects: map[string][]byte{}, headers: map[string]http.Header{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") || strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
				b = decodeAWSChunked(b)
			}
			f.objects[r.URL.Path] = b
			f.headers[r.URL.Path] = r.Header.Clone()
			w.Header().Set("ETag", `"abc123"`)
			w.WriteHeader(200)
		case http.MethodGet, http.MethodHead:
			b, ok := f.objects[r.URL.Path]
			if !ok {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(404)
				io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
				return
			}
			w.Header().Set("ETag", `"abc123"`)
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(200)
			if r.Method == http.MethodGet {
				w.Write(b)
			}
		case http.MethodDelete:
			delete(f.objects, r.URL.Path)
			w.WriteHeader(204)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func objectsFor(t *testing.T, f *fakeS3) *Objects {
	cfg := config.New()
	cfg.Set("minio.server", f.URL)
	cfg.Set("minio.access.key", "akey")
	cfg.Set("minio.secret.key", "skey")
	cfg.Set("minio.region", "us-east-1")
	cfg.Set("minio.bucket", "pbucket")
	o, err := New(cfg)
	if err != nil || o == nil {
		t.Fatalf("New: %v %v", o, err)
	}
	return o
}

func TestNotConfigured(t *testing.T) {
	cfg := config.New()
	cfg.Set("minio.server", "http://x")
	if o, err := New(cfg); o != nil || err != nil {
		t.Fatal("expected nil without keys")
	}
}

func TestObjectName(t *testing.T) {
	p := &store.Paste{Key: "WOHstLvW", UserID: store.Ptr("cbXYxTur")}
	if got := ObjectName(p); got != "pastes/cbXYxTur/WO/Hs/WOHstLvW/contents.txt" {
		t.Error(got)
	}
	p = &store.Paste{Key: "abc"}
	if got := ObjectName(p); got != "pastes/anonymous/abc/contents.txt" {
		t.Error(got)
	}
}

func TestStoreFetchDelete(t *testing.T) {
	f := newFakeS3(t)
	o := objectsFor(t, f)
	p := &store.Paste{ID: 3, Key: "WOHstLvW", UserID: store.Ptr("cbXYxTur")}
	ref, err := o.Store(p, "minio content")
	if err != nil {
		t.Fatal(err)
	}
	path := "/pbucket/pastes/cbXYxTur/WO/Hs/WOHstLvW/contents.txt"
	if string(f.objects[path]) != "minio content" {
		t.Fatalf("stored %q", f.objects[path])
	}
	h := f.headers[path]
	if h.Get("Content-Type") != "text/plain" {
		t.Errorf("content type %q", h.Get("Content-Type"))
	}
	// The Java server sent the same tags
	if h.Get("X-Amz-Tagging") != "paste=WOHstLvW&userId=cbXYxTur" {
		t.Errorf("tags %q", h.Get("X-Amz-Tagging"))
	}
	var got, want map[string]any
	json.Unmarshal([]byte(ref), &got)
	json.Unmarshal([]byte(`{"server":"`+f.URL+`","bucket":"pbucket","objectName":"pastes/cbXYxTur/WO/Hs/WOHstLvW/contents.txt","region":"us-east-1","etag":"abc123"}`), &want)
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Errorf("ref\n got %s\nwant %s", gb, wb)
	}

	p.Content, p.StorageType = &ref, store.Ptr(store.StorageS3)
	content, err := o.Fetch(p)
	if err != nil || content != "minio content" {
		t.Fatalf("fetch %q %v", content, err)
	}
	if err := o.Delete(p); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects[path]; ok {
		t.Error("object not deleted")
	}
}

func TestReadsReferenceWrittenByJava(t *testing.T) {
	f := newFakeS3(t)
	o := objectsFor(t, f)
	f.objects["/pbucket/pastes/cbXYxTur/WO/Hs/WOHstLvW/contents.txt"] = []byte("from java")
	// The content column exactly as the Java server wrote it (with escaped slashes)
	javaRef := `{"server":"http:\/\/127.0.0.1:19200","bucket":"pbucket","objectName":"pastes\/cbXYxTur\/WO\/Hs\/WOHstLvW\/contents.txt","region":"us-east-1","etag":"abc123"}`
	p := &store.Paste{Key: "WOHstLvW", Content: &javaRef, StorageType: store.Ptr(store.StorageS3)}
	if c, err := o.Fetch(p); err != nil || c != "from java" {
		t.Fatalf("got %q %v", c, err)
	}
	// Without a bucket the configured one is used; a missing region is fine
	noBucket := `{"objectName":"pastes\/cbXYxTur\/WO\/Hs\/WOHstLvW\/contents.txt"}`
	p.Content = &noBucket
	if c, err := o.Fetch(p); err != nil || c != "from java" {
		t.Fatalf("got %q %v", c, err)
	}
	bad := "not json"
	p.Content = &bad
	if _, err := o.Fetch(p); err == nil {
		t.Error("expected an error")
	}
}

func TestStoreWithoutRegionWritesNull(t *testing.T) {
	ref, _ := json.Marshal(Ref{Server: "s", Bucket: "b", ObjectName: "o", ETag: "e"})
	if !strings.Contains(string(ref), `"region":null`) {
		t.Errorf("got %s", ref)
	}
}

func TestEndpoint(t *testing.T) {
	cases := map[string]struct {
		host   string
		secure bool
	}{
		"http://minio:9000":   {"minio:9000", false},
		"https://s3.example/": {"s3.example", true},
		"minio:9000":          {"minio:9000", true},
	}
	for in, want := range cases {
		host, secure, err := endpoint(in)
		if err != nil || host != want.host || secure != want.secure {
			t.Errorf("%s: %s %v %v", in, host, secure, err)
		}
	}
}

// With MinIO set on the store, saving a paste moves its content to S3 and reading it fetches it back.
func TestStoreRoundTripThroughSavePaste(t *testing.T) {
	f := newFakeS3(t)
	a := testapp.New(t, nil)
	a.Store.Objects = objectsFor(t, f)
	p := store.NewPaste()
	p.Key = "abcdEFGH"
	p.SetContent("long enough for s3")
	if err := a.Store.SavePaste(p); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var fresh *store.Paste
	for time.Now().Before(deadline) {
		fresh = a.Store.PasteByKey("abcdEFGH")
		if fresh.GetStorageType() == store.StorageS3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fresh.GetStorageType() != store.StorageS3 || !strings.Contains(fresh.RawContent(), `"objectName":"pastes/anonymous/ab/cd/abcdEFGH/contents.txt"`) {
		t.Fatalf("not moved to S3: %s %s", fresh.GetStorageType(), fresh.RawContent())
	}
	if c := a.Store.Content(fresh, false); c != "long enough for s3" {
		t.Errorf("content %q", c)
	}
	if err := a.Store.DeletePaste(fresh); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	n := len(f.objects)
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("%d objects left", n)
	}
}
