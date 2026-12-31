package analytics

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

type chRequest struct{ Query, Database, Body, Auth, ContentType string }

// fakeClickHouse records statements and answers SELECTs with canned JSONEachRow rows.
type fakeClickHouse struct {
	*httptest.Server
	mu      sync.Mutex
	reqs    []chRequest
	answers map[string]string // statement prefix -> body
	fail    bool
}

func newFakeClickHouse(t *testing.T) *fakeClickHouse {
	f := &fakeClickHouse{answers: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reqs = append(f.reqs, chRequest{q.Get("query"), q.Get("database"), string(b), r.Header.Get("Authorization"), r.Header.Get("Content-Type")})
		if f.fail {
			w.WriteHeader(500)
			io.WriteString(w, "Code: 999. DB::Exception: down")
			return
		}
		for prefix, body := range f.answers {
			if strings.HasPrefix(q.Get("query"), prefix) {
				io.WriteString(w, body)
				return
			}
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeClickHouse) requests() []chRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chRequest{}, f.reqs...)
}

func newCfg(f *fakeClickHouse, extra map[string]string) *config.Config {
	cfg := config.New()
	cfg.Set("analytics.clickhouse.url", f.URL+"/")
	cfg.Set("analytics.iphashsalt", "salt1")
	for k, v := range extra {
		cfg.Set(k, v)
	}
	return cfg
}

// javaCreate is the statement the Java server sent at start-up (recorded).
const javaCreate = "CREATE TABLE IF NOT EXISTS default.pastefy_analytics_visits (paste_key FixedString(8), paste_visibility LowCardinality(String), paste_user_id Nullable(FixedString(8)), visit_type LowCardinality(String), visited_at DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)), country LowCardinality(String), region LowCardinality(String), city LowCardinality(String), visitor_user_id Nullable(FixedString(8)), browser LowCardinality(String), device_type LowCardinality(String), os LowCardinality(String), ip_hash Nullable(UInt64), referer_host String, acquisition LowCardinality(String), is_bot UInt8) ENGINE = MergeTree PARTITION BY toYYYYMM(visited_at) ORDER BY (paste_key, visited_at) TTL visited_at + INTERVAL 90 DAY DELETE"

func TestSetupCreatesTableLikeJava(t *testing.T) {
	f := newFakeClickHouse(t)
	s := New(newCfg(f, nil))
	if s == nil {
		t.Fatal("analytics not enabled")
	}
	r := f.requests()
	if len(r) != 1 || r[0].Query != javaCreate || r[0].Database != "default" || r[0].Body != "" {
		t.Fatalf("got %+v", r)
	}
	if r[0].Auth != "Basic ZGVmYXVsdDo=" || r[0].ContentType != "text/plain; charset=utf-8" {
		t.Errorf("headers %q %q", r[0].Auth, r[0].ContentType)
	}
}

func TestDisabledCases(t *testing.T) {
	f := newFakeClickHouse(t)
	if New(config.New()) != nil {
		t.Error("enabled without URL")
	}
	if New(newCfg(f, map[string]string{"analytics.iphashsalt": " "})) != nil {
		t.Error("enabled without salt")
	}
	if New(newCfg(f, map[string]string{"analytics.clickhouse.table": "bad-name"})) != nil {
		t.Error("enabled with an invalid table name")
	}
	f.fail = true
	if New(newCfg(f, nil)) != nil {
		t.Error("enabled although the table couldn't be created")
	}
	if New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false"})) == nil {
		t.Error("automigrate=false should not contact ClickHouse at start")
	}
}

func ctxFor(method, target string, headers map[string]string, remote string) *httpx.Ctx {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remote
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return &httpx.Ctx{W: httptest.NewRecorder(), R: r}
}

func TestTrackAndFlushWriteJavaRows(t *testing.T) {
	f := newFakeClickHouse(t)
	s := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false"}))
	s.Now = func() time.Time { return time.Date(2026, 12, 30, 0, 22, 35, 791_000_000, time.UTC) }
	p := &store.Paste{Key: "RtsQDofs", Visibility: store.Ptr("PUBLIC"), UserID: store.Ptr("cbXYxTur")}
	s.Track(ctxFor("GET", "http://localhost:18195/api/v2/paste/RtsQDofs?from_frontend=true", map[string]string{
		"User-Agent":      "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Version/17.0 Mobile/15E148 Safari/604.1",
		"Referer":         "https://www.Google.com/search?q=x",
		"X-Forwarded-For": "1.2.3.4",
	}, "127.0.0.1:5555"), p, nil, app.VisitPage)
	s.Track(ctxFor("GET", "http://localhost:18195/RtsQDofs/raw", map[string]string{"User-Agent": "curl/8.0"}, "127.0.0.1:5556"),
		p, &store.User{ID: "cbXYxTur"}, app.VisitRaw)
	s.Flush()
	r := f.requests()
	if len(r) != 1 || r[0].Query != "INSERT INTO default.pastefy_analytics_visits FORMAT JSONEachRow" {
		t.Fatalf("got %+v", r)
	}
	// Recorded from the Java server for the same two visits (only the second's time differs)
	want := `{"paste_key":"RtsQDofs","paste_visibility":"PUBLIC","paste_user_id":"cbXYxTur","visit_type":"PAGE","visited_at":"2026-12-30 00:22:35.791","country":"","region":"","city":"","browser":"SAFARI","device_type":"MOBILE","os":"IOS","ip_hash":15170446450552731244,"referer_host":"www.google.com","acquisition":"ORGANIC_SEARCH","is_bot":0}
{"paste_key":"RtsQDofs","paste_visibility":"PUBLIC","paste_user_id":"cbXYxTur","visit_type":"RAW","visited_at":"2026-12-30 00:22:35.791","country":"","region":"","city":"","visitor_user_id":"cbXYxTur","browser":"CURL","device_type":"BOT","os":"UNKNOWN","ip_hash":15170446450552731244,"referer_host":"","acquisition":"DIRECT","is_bot":1}
`
	if r[0].Body != want {
		t.Errorf("\n got %s\nwant %s", r[0].Body, want)
	}
}

func TestBotsSkippedAndFailedBatchesRequeued(t *testing.T) {
	f := newFakeClickHouse(t)
	s := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false", "analytics.trackbots": "false", "analytics.batchsize": "2"}))
	p := &store.Paste{Key: "abcdefgh", Visibility: store.Ptr("PUBLIC")}
	s.Track(ctxFor("GET", "/", map[string]string{"User-Agent": "Googlebot/2.1"}, "1.1.1.1:1"), p, nil, app.VisitPage)
	if len(s.queue) != 0 {
		t.Fatal("bot visit queued")
	}
	for i := 0; i < 3; i++ {
		s.Track(ctxFor("GET", "/", map[string]string{"User-Agent": "Mozilla/5.0 Firefox/120.0"}, "1.1.1.1:1"), p, nil, app.VisitPage)
	}
	f.fail = true
	s.Flush()
	if len(s.queue) != 3 {
		t.Fatalf("queue %d after failure", len(s.queue))
	}
	f.fail = false
	s.Flush() // a full batch of 2; the rest waits for the next run, as in the Java server
	if len(s.queue) != 1 {
		t.Fatalf("queue %d after one run", len(s.queue))
	}
	s.Flush()
	if len(s.queue) != 0 {
		t.Fatalf("queue %d after success", len(s.queue))
	}
	var rows int
	for _, r := range f.requests() {
		if strings.HasPrefix(r.Query, "INSERT") {
			rows += strings.Count(r.Body, "\n")
		}
	}
	if rows != 3+2 { // the failed batch of 2 was sent twice
		t.Errorf("%d rows sent", rows)
	}
}

func TestQueueFullDrops(t *testing.T) {
	f := newFakeClickHouse(t)
	s := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false", "analytics.batchsize": "1", "analytics.queuecapacity": "1"}))
	p := &store.Paste{Key: "abcdefgh"}
	s.Track(ctxFor("GET", "/", nil, "1.1.1.1:1"), p, nil, app.VisitPage)
	s.Track(ctxFor("GET", "/", nil, "1.1.1.1:1"), p, nil, app.VisitPage)
	if len(s.queue) != 1 || s.dropped.Load() != 1 {
		t.Errorf("queue %d dropped %d", len(s.queue), s.dropped.Load())
	}
}

func TestIPSources(t *testing.T) {
	f := newFakeClickHouse(t)
	mk := func(extra map[string]string) *Service {
		extra["analytics.clickhouse.automigrate"] = "false"
		return New(newCfg(f, extra))
	}
	h := map[string]string{"X-Forwarded-For": "9.9.9.9, 10.0.0.1", "CF-Connecting-IP": "[2001:db8::1]", "X-Real-IP": "8.8.8.8:443"}
	c := ctxFor("GET", "/", h, "127.0.0.1:1234")
	if ip := mk(map[string]string{}).resolveIP(c); ip != "127.0.0.1" {
		t.Errorf("direct %s", ip)
	}
	if ip := mk(map[string]string{"analytics.ipsource": "XFF"}).resolveIP(c); ip != "9.9.9.9" {
		t.Errorf("xff %s", ip)
	}
	if ip := mk(map[string]string{"analytics.ipsource": "cloudflare"}).resolveIP(c); ip != "2001:db8::1" {
		t.Errorf("cf %s", ip)
	}
	if ip := mk(map[string]string{"analytics.ipheader": "X-Real-IP", "analytics.ipsource": "xff"}).resolveIP(c); ip != "8.8.8.8" {
		t.Errorf("header %s", ip)
	}
	s := mk(map[string]string{})
	if h := s.HashIP("127.0.0.1"); h == nil || *h != 15170446450552731244 {
		t.Errorf("hash %v", h)
	}
	if s.HashIP("") != nil {
		t.Error("hash of no IP")
	}
}

func TestUserAgentAndAcquisition(t *testing.T) {
	cases := []struct {
		ua               string
		browser, dev, os string
		bot              bool
	}{
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120.0 Safari/537.36 Edg/120.0", "EDGE", "DESKTOP", "WINDOWS", false},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Gecko/20100101 Firefox/121.0", "FIREFOX", "DESKTOP", "MACOS", false},
		{"Mozilla/5.0 (Linux; Android 14) Chrome/120.0 Mobile Safari/537.36", "CHROME", "MOBILE", "ANDROID", false},
		{"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) Version/17.0 Safari/604.1", "SAFARI", "TABLET", "IOS", false},
		{"curl/8.0", "CURL", "BOT", "UNKNOWN", true},
		{"python-requests/2.31", "BOT", "BOT", "UNKNOWN", true},
		{"", "UNKNOWN", "DESKTOP", "UNKNOWN", false},
		{"Mozilla/5.0 (X11; Linux x86_64)", "UNKNOWN", "DESKTOP", "LINUX", false},
	}
	for _, c := range cases {
		got := ParseUserAgent(c.ua)
		if got.Browser != c.browser || got.DeviceType != c.dev || got.OS != c.os || got.Bot != c.bot {
			t.Errorf("%q: %+v", c.ua, got)
		}
	}
	acq := map[[2]string]string{
		{"", "x"}:                          "DIRECT",
		{"pastefy.app", "pastefy.app:443"}: "INTERNAL",
		{"duckduckgo.com", "p"}:            "ORGANIC_SEARCH",
		{"gitlab.com", "p"}:                "DEVELOPER_REFERRAL",
		{"bsky.app", "p"}:                  "SOCIAL",
		{"example.org", "p"}:               "REFERRAL",
	}
	for in, want := range acq {
		if got := Acquisition(in[0], in[1]); got != want {
			t.Errorf("%v: %s", in, got)
		}
	}
	if RefererHost("https://WWW.Example.COM:8443/x") != "www.example.com" || RefererHost("not a url") != "" || RefererHost("") != "" {
		t.Error("referer host")
	}
}

func TestQueryStatementsMatchJava(t *testing.T) {
	f := newFakeClickHouse(t)
	f.answers["SELECT count()"] = `{"total_visits":"5","unique_visitors":"3","bot_visits":"1"}` + "\n"
	f.answers["SELECT formatDateTime"] = `{"bucket":"2026-11-02T00:00:00Z","visits":"5","unique_visitors":"3"}` + "\n"
	f.answers["SELECT toString"] = `{"value":"SAFARI","visits":"4","unique_visitors":2}` + "\n" + `{"value":"CURL","visits":1,"unique_visitors":1}` + "\n"
	s := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false"}))
	c := ctxFor("GET", "/api/v2/analytics/user?from=2026-12-01T00:00:00Z&to=2026-11-01T00:00:00Z&interval=week&group_by=browser&os=IOS&is_bot=true&paste_key=x", nil, "1.1.1.1:1")
	q := QueryFrom(c, time.Now())
	q.Filters.Set("paste_user_id", "cbXYxTur")
	res, err := s.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(res)
	if string(got) != `{"total_visits":5,"unique_visitors":3,"bot_visits":1,"bot_tracking_enabled":true,"series":[{"bucket":"2026-11-02T00:00:00Z","visits":5,"unique_visitors":3}],"breakdown":[{"value":"SAFARI","visits":4,"unique_visitors":2},{"value":"CURL","visits":1,"unique_visitors":1}]}` {
		t.Errorf("response %s", got)
	}
	// Recorded from the Java server (its filter order is random; this one uses the documented column order)
	where := " WHERE visited_at >= parseDateTime64BestEffort('2026-11-01 00:00:00.000') AND visited_at <= parseDateTime64BestEffort('2026-12-01 00:00:00.000') AND paste_key = 'x' AND os = 'IOS' AND is_bot = 1 AND paste_user_id = 'cbXYxTur'"
	want := []string{
		"SELECT count() AS total_visits, uniqExact(ip_hash) AS unique_visitors, countIf(is_bot = 1) AS bot_visits FROM default.pastefy_analytics_visits" + where + " FORMAT JSONEachRow",
		"SELECT formatDateTime(toStartOfWeek(visited_at), '%FT%TZ', 'UTC') AS bucket, count() AS visits, uniqExact(ip_hash) AS unique_visitors FROM default.pastefy_analytics_visits" + where + " GROUP BY bucket ORDER BY bucket FORMAT JSONEachRow",
		"SELECT toString(browser) AS value, count() AS visits, uniqExact(ip_hash) AS unique_visitors FROM default.pastefy_analytics_visits" + where + " GROUP BY value ORDER BY visits DESC LIMIT 25 FORMAT JSONEachRow",
	}
	r := f.requests()
	if len(r) != 3 {
		t.Fatalf("%d requests", len(r))
	}
	for i := range want {
		if r[i].Query != want[i] {
			t.Errorf("statement %d\n got %s\nwant %s", i, r[i].Query, want[i])
		}
	}
}

func TestQueryWithoutBotTrackingAndEscaping(t *testing.T) {
	f := newFakeClickHouse(t)
	s := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false", "analytics.trackbots": "false"}))
	c := ctxFor("GET", "/x?group_by=is_bot&is_bot=1&include_summary=FALSE&city="+url.QueryEscape(`O'Hare\`), nil, "1.1.1.1:1")
	res, err := s.Query(QueryFrom(c, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	if res.BotTrackingEnabled || len(res.Series) != 0 || len(res.Breakdown) != 0 {
		t.Errorf("got %+v", res)
	}
	r := f.requests()
	if len(r) != 1 {
		t.Fatalf("%d requests", len(r))
	}
	want := `SELECT toString(country) AS value, count() AS visits, uniqExact(ip_hash) AS unique_visitors FROM default.pastefy_analytics_visits WHERE visited_at >= parseDateTime64BestEffort('2026-11-30 00:00:00.000') AND visited_at <= parseDateTime64BestEffort('2026-12-30 00:00:00.000') AND is_bot = 0 AND city = 'O\'Hare\\' GROUP BY value ORDER BY visits DESC LIMIT 25 FORMAT JSONEachRow`
	if r[0].Query != want {
		t.Errorf("\n got %s\nwant %s", r[0].Query, want)
	}
}

func TestQueryDefaultsAndBadValues(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	q := QueryFrom(ctxFor("GET", "/x?from=garbage&interval=year&group_by=ip_hash", nil, "1.1.1.1:1"), now)
	if !q.From.Equal(now.Add(-30*24*time.Hour)) || !q.To.Equal(now) || q.Interval != "day" || q.GroupBy != "country" ||
		!q.IncludeSummary || !q.IncludeBreakdown {
		t.Errorf("got %+v", q)
	}
}

// The routes answer like the Java server: sign-in, permission and owner checks first, then FeatureDisabled when
// analytics is off.
func TestRoutes(t *testing.T) {
	a := testapp.New(t, nil)
	a.SetupMiddleware()
	f := newFakeClickHouse(t)
	f.answers["SELECT count()"] = `{"total_visits":"2","unique_visitors":"1","bot_visits":"0"}` + "\n"
	svc := New(newCfg(f, map[string]string{"analytics.clickhouse.automigrate": "false"}))
	Routes(a, svc)
	owner := testapp.User(t, a, "owner001", "owner")
	other := testapp.User(t, a, "other001", "other")
	admin := testapp.User(t, a, "admin001", "admin")
	a.DB.Exec("UPDATE `pastefy_users` SET `type` = 'ADMIN' WHERE `id` = 'admin001'")
	testapp.Paste(t, a, "pasteKey", "t", "c", owner)
	keys := map[string]string{}
	for i, u := range []*store.User{owner, other, admin} {
		k := strings.Repeat(string(rune('a'+i)), 60)
		keys[u.ID] = k
		a.DB.Insert("auth_keys", &store.AuthKey{Key: store.Ptr(k), UserID: store.Ptr(u.ID), Type: store.Ptr(store.AuthKeyAPI), CreatedAt: store.Now(), UpdatedAt: store.Now()})
	}
	scoped := strings.Repeat("s", 60)
	a.DB.Insert("auth_keys", &store.AuthKey{Key: store.Ptr(scoped), UserID: store.Ptr(owner.ID), Type: store.Ptr(store.AuthKeyAccessToken), Scopes: store.Ptr(`["pastes:read"]`), CreatedAt: store.Now(), UpdatedAt: store.Now()})
	call := func(path, key string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		a.Router.ServeHTTP(w, r)
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		if e, ok := body["exception"].(string); ok {
			return w.Code, e
		}
		return w.Code, "ok"
	}
	cases := []struct {
		path, user string
		code       int
		result     string
	}{
		{"/api/v2/analytics/user", "", 401, "AuthenticationException"},
		{"/api/v2/analytics/user", "owner001", 200, "ok"},
		{"/api/v2/analytics/pastes/pasteKey", "owner001", 200, "ok"},
		{"/api/v2/analytics/pastes/pasteKey", "other001", 403, "PermissionsDeniedException"},
		{"/api/v2/analytics/pastes/pasteKey", "admin001", 200, "ok"},
		{"/api/v2/analytics/pastes/missing", "admin001", 403, "PermissionsDeniedException"},
		{"/api/v2/analytics/admin", "owner001", 403, "PermissionsDeniedException"},
		{"/api/v2/analytics/admin", "admin001", 200, "ok"},
		{"/api/v2/analytics/user", "scoped", 403, "PermissionsDeniedException"},
	}
	for _, c := range cases {
		key := keys[c.user]
		if c.user == "scoped" {
			key = scoped
		}
		code, res := call(c.path, key)
		if code != c.code || res != c.result {
			t.Errorf("%s as %s: %d %s, want %d %s", c.path, c.user, code, res, c.code, c.result)
		}
	}
	// Analytics off
	b := testapp.New(t, nil)
	b.SetupMiddleware()
	Routes(b, nil)
	testapp.User(t, b, "owner001", "owner")
	b.DB.Insert("auth_keys", &store.AuthKey{Key: store.Ptr(keys["owner001"]), UserID: store.Ptr("owner001"), Type: store.Ptr(store.AuthKeyAPI), CreatedAt: store.Now(), UpdatedAt: store.Now()})
	r := httptest.NewRequest("GET", "/api/v2/analytics/user", nil)
	r.Header.Set("Authorization", "Bearer "+keys["owner001"])
	w := httptest.NewRecorder()
	b.Router.ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), `"exception":"FeatureDisabledException"`) {
		t.Errorf("disabled: %d %s", w.Code, w.Body.String())
	}
}
