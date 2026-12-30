package integrations

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

func captureLog(t *testing.T, f func()) string {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	f()
	return buf.String()
}

func TestNothingConfigured(t *testing.T) {
	a := testapp.New(t, nil)
	a.SetupMiddleware()
	out := captureLog(t, func() { Register(a) })
	if out != "" {
		t.Errorf("unexpected log output: %q", out)
	}
	if a.AIEnabled || a.AnalyticsEnabled || a.ElasticEnabled || a.AI != nil || a.Analytics != nil || a.CountIndexedPastes != nil {
		t.Error("an integration is on")
	}
	if a.Store.Cache != nil || a.Store.Objects != nil || a.Store.Search != nil || a.Store.AI != nil {
		t.Error("a store hook is set")
	}
	for _, name := range []string{"automigrateelastic", "syncelastic", "syncminio", "movesmallfilestodb"} {
		if _, ok := app.LookupCommand(name); !ok {
			t.Errorf("command %s missing", name)
		}
	}
	// Without the services the commands stop with a message
	cmd, _ := app.LookupCommand("syncelastic")
	if code := cmd.Run(a, nil); code != 1 {
		t.Errorf("syncelastic without Elasticsearch: %d", code)
	}
}

func TestBadAISettingStops(t *testing.T) {
	a := testapp.New(t, map[string]string{"ai.provider": "google"})
	code := 0
	exit = func(c int) { code = c }
	defer func() { exit = os.Exit }()
	out := captureLog(t, func() { setupAI(a) })
	if code != 1 || !strings.Contains(out, "AI_GOOGLE_TOKEN is required") {
		t.Errorf("code %d, log %q", code, out)
	}
}

func TestAIAndAnalyticsSwitchOn(t *testing.T) {
	ch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ch.Close()
	a := testapp.New(t, map[string]string{"ai.antrophic.token": "tok", "analytics.clickhouse.url": ch.URL, "analytics.iphashsalt": "s",
		"redis.host": "127.0.0.1", "redis.port": "1"})
	a.SetupMiddleware()
	Register(a)
	if !a.AIEnabled || a.AI == nil || a.Store.AI == nil || !a.AnalyticsEnabled || a.Analytics == nil || a.Store.Cache == nil {
		t.Errorf("ai %v analytics %v cache %v", a.AIEnabled, a.AnalyticsEnabled, a.Store.Cache != nil)
	}
}

func TestParseOptions(t *testing.T) {
	size := &intOption{"-s", "--size", "Batch size", 100}
	iter := &intOption{"-i", "--iterations", "Iterations", 2000}
	ok, _ := parseOptions("x", "d", []string{"-s", "5", "--iterations=7"}, []*intOption{size, iter})
	if !ok || size.value != 5 || iter.value != 7 {
		t.Errorf("%v %d %d", ok, size.value, iter.value)
	}
	ok, _ = parseOptions("x", "d", []string{"-s9", "--size", "3", "-i=4"}, []*intOption{size, iter})
	if !ok || size.value != 3 || iter.value != 4 {
		t.Errorf("%v %d %d", ok, size.value, iter.value)
	}
	if ok, code := parseOptions("x", "d", []string{"-s", "abc"}, []*intOption{size}); ok || code != 2 {
		t.Error("bad number accepted")
	}
	if ok, code := parseOptions("x", "d", []string{"--bogus"}, []*intOption{size}); ok || code != 2 {
		t.Error("unknown option accepted")
	}
	if ok, code := parseOptions("x", "d", []string{"-h"}, []*intOption{size}); ok || code != 0 {
		t.Error("help")
	}
}

// fakeES answers every Elasticsearch call successfully and counts indexed documents.
func fakeES(t *testing.T) (*httptest.Server, func() int) {
	var mu sync.Mutex
	indexed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/_doc/") {
			mu.Lock()
			indexed++
			mu.Unlock()
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"acknowledged":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return indexed }
}

func TestSyncElasticCommand(t *testing.T) {
	srv, indexed := fakeES(t)
	a := testapp.New(t, map[string]string{"elasticsearch.url": srv.URL, "elasticsearch.apikey": "k"})
	svc := &services{}
	setupElastic(a, svc)
	if !a.ElasticEnabled {
		t.Fatal("elastic off")
	}
	for i, k := range []string{"aaaa1111", "bbbb2222", "cccc3333", "dddd4444", "eeee5555"} {
		p := testapp.Paste(t, a, k, "t", "c", nil)
		if i == 0 {
			a.DB.Exec("UPDATE `pastefy_pastes` SET `indexed_in_elastic` = ? WHERE `id` = ?", true, p.ID)
		}
	}
	if code := syncElastic(a, svc, []string{"-s", "2", "-i", "3", "-t", "2"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if indexed() != 4 {
		t.Errorf("indexed %d, want 4", indexed())
	}
	if n := a.DB.Count("SELECT COUNT(*) FROM `pastefy_pastes` WHERE `indexed_in_elastic` = ?", true); n != 5 {
		t.Errorf("%d marked as indexed", n)
	}
	if code := addAndRunAutomigrate(a, svc); code != 0 {
		t.Errorf("automigrateelastic exit %d", code)
	}
}

func addAndRunAutomigrate(a *app.App, svc *services) int {
	addCommands(a, svc)
	cmd, _ := app.LookupCommand("automigrateelastic")
	return cmd.Run(a, nil)
}

// s3 is a minimal in-memory S3 for the MinIO commands.
func fakeS3(t *testing.T) (*httptest.Server, map[string]string) {
	var mu sync.Mutex
	objects := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
				// aws-chunked: "<hex>;chunk-signature=...\r\n<data>\r\n0;..."
				parts := strings.SplitN(body, "\r\n", 3)
				body = parts[1]
			}
			objects[r.URL.Path] = body
			w.Header().Set("ETag", `"e"`)
		case http.MethodGet:
			w.Header().Set("Last-Modified", "Wed, 30 Dec 2026 00:00:00 GMT")
			w.Header().Set("ETag", `"e"`)
			io.WriteString(w, objects[r.URL.Path])
		case http.MethodDelete:
			delete(objects, r.URL.Path)
			w.WriteHeader(204)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, objects
}

func TestMinioCommands(t *testing.T) {
	srv, objects := fakeS3(t)
	a := testapp.New(t, map[string]string{"minio.server": srv.URL, "minio.access.key": "a", "minio.secret.key": "b",
		"minio.region": "us-east-1", "minio.bucket": "bkt"})
	svc := &services{}
	setupMinio(a, svc)
	small := testapp.Paste(t, a, "smal1111", "t", "tiny", nil)
	big := testapp.Paste(t, a, "bigg2222", "t", strings.Repeat("x", 50), nil)
	file := testapp.Paste(t, a, "file3333", "t", "", nil)
	a.DB.Exec("UPDATE `pastefy_pastes` SET `type` = ? WHERE `id` = ?", store.PasteTypeFile, file.ID)
	if code := syncMinio(a, svc, []string{"-s", "10", "-i", "1"}); code != 0 {
		t.Fatalf("syncminio exit %d", code)
	}
	if len(objects) != 2 || objects["/bkt/pastes/anonymous/sm/al/smal1111/contents.txt"] != "tiny" {
		t.Fatalf("objects %v", objects)
	}
	if p := a.Store.PasteByID(file.ID); p.GetStorageType() != store.StorageDatabase {
		t.Error("FILE paste moved")
	}
	for _, id := range []int{small.ID, big.ID} {
		p := a.Store.PasteByID(id)
		if p.GetStorageType() != store.StorageS3 || !strings.Contains(p.RawContent(), `"bucket":"bkt"`) {
			t.Fatalf("paste %d: %s %s", id, p.GetStorageType(), p.RawContent())
		}
	}
	if code := moveSmallFilesToDB(a, svc, []string{"-s", "10", "-i", "1", "-m", "20"}); code != 0 {
		t.Fatalf("movesmallfilestodb exit %d", code)
	}
	p := a.Store.PasteByID(small.ID)
	if p.GetStorageType() != store.StorageDatabase || p.RawContent() != "tiny" || store.Deref(p.Length) != 4 {
		t.Errorf("small paste: %s %q", p.GetStorageType(), p.RawContent())
	}
	if a.Store.PasteByID(big.ID).GetStorageType() != store.StorageS3 {
		t.Error("big paste moved back")
	}
	if _, ok := objects["/bkt/pastes/anonymous/sm/al/smal1111/contents.txt"]; ok || len(objects) != 1 {
		t.Errorf("objects %v", objects)
	}
}
