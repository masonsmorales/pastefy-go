package elastic

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

type request struct {
	Method, Path, Body string
	Auth               string
}

// fakeES imitates the Elasticsearch endpoints the server calls and records the requests.
type fakeES struct {
	*httptest.Server
	mu          sync.Mutex
	reqs        []request
	indexExists bool
	hits        string
	// failMethod answers every request with this method with failStatus (for example DELETE with 503)
	failMethod string
	failStatus int
}

func newFakeES(t *testing.T) *fakeES {
	f := &fakeES{hits: "[]"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, request{r.Method, r.URL.Path, string(b), r.Header.Get("Authorization")})
		exists, hits, failMethod, failStatus := f.indexExists, f.hits, f.failMethod, f.failStatus
		f.mu.Unlock()
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == failMethod:
			w.WriteHeader(failStatus)
			io.WriteString(w, `{"error":"failed"}`)
		case r.Method == http.MethodHead:
			if exists {
				w.WriteHeader(200)
			} else {
				w.WriteHeader(404)
			}
		case strings.HasSuffix(r.URL.Path, "/_search"):
			io.WriteString(w, `{"took":1,"timed_out":false,"hits":{"total":{"value":1,"relation":"eq"},"hits":`+hits+`}}`)
		case strings.HasSuffix(r.URL.Path, "/_count"):
			io.WriteString(w, `{"count":7}`)
		default:
			io.WriteString(w, `{"acknowledged":true,"result":"created"}`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeES) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request{}, f.reqs...)
}

// saw reports whether a request "METHOD /path" was sent.
func (f *fakeES) saw(want string) bool {
	for _, r := range f.requests() {
		if r.Method+" "+r.Path == want {
			return true
		}
	}
	return false
}

func (f *fakeES) last(t *testing.T) request {
	r := f.requests()
	if len(r) == 0 {
		t.Fatal("no request")
	}
	return r[len(r)-1]
}

// canonical parses JSON and sorts the clause lists of bool queries (their order doesn't change the result).
func canonical(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("bad JSON %q: %v", s, err)
	}
	var walk func(v any, key string) any
	walk = func(v any, key string) any {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				x[k] = walk(val, k)
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i], "")
			}
			if key == "must" || key == "should" || key == "must_not" || key == "filter" {
				sort.Slice(x, func(i, j int) bool {
					a, _ := json.Marshal(x[i])
					b, _ := json.Marshal(x[j])
					return string(a) < string(b)
				})
			}
		}
		return v
	}
	b, _ := json.Marshal(walk(v, ""))
	return string(b)
}

func clientFor(t *testing.T, f *fakeES, exists bool) *Client {
	f.indexExists = exists
	cfg := config.New()
	cfg.Set("elasticsearch.url", f.URL)
	cfg.Set("elasticsearch.apikey", "testkey")
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// javaMapping is the index creation body the Java server sent (recorded from it).
// javaMapping is the Java server's mapping (since 41d023c it no longer has user.eMail)
const javaMapping = `{"mappings":{"properties":{"visibility":{"type":"keyword"},"forkedFrom":{"type":"keyword"},"title":{"type":"text","fields":{"keyword":{"type":"keyword"}}},"type":{"type":"keyword"},"expireAt":{"type":"date"},"version":{"type":"integer"},"userId":{"type":"keyword"},"content":{"type":"text"},"engagementScore":{"type":"integer"},"tags":{"type":"keyword"},"createdAt":{"type":"date"},"starCount":{"type":"integer"},"folder":{"type":"keyword"},"encrypted":{"type":"boolean"},"starredBy":{"type":"keyword"},"storageType":{"type":"keyword"},"user":{"type":"object","properties":{"authProvider":{"type":"keyword"},"createdAt":{"type":"date"},"uniqueName":{"type":"text","fields":{"keyword":{"type":"keyword"}}},"name":{"type":"text","fields":{"keyword":{"type":"keyword"}}},"id":{"type":"keyword"},"avatar":{"type":"text"},"type":{"type":"keyword"},"authId":{"type":"keyword"},"updatedAt":{"type":"date"}}},"key":{"type":"keyword"},"updatedAt":{"type":"date"}}}}`

func TestMigrateCreatesIndexLikeJava(t *testing.T) {
	f := newFakeES(t)
	c := clientFor(t, f, false)
	if c.IndexAvailable(PastesIndex) {
		t.Fatal("index should be missing")
	}
	if err := c.Migrate(); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if len(reqs) != 2 || reqs[0].Method != "HEAD" || reqs[0].Path != "/pastefy_pastes" {
		t.Fatalf("requests: %+v", reqs)
	}
	if !strings.EqualFold(reqs[0].Auth, "ApiKey testkey") { // the scheme name is case-insensitive
		t.Errorf("auth header %q", reqs[0].Auth)
	}
	if reqs[1].Method != "PUT" || reqs[1].Path != "/pastefy_pastes" {
		t.Fatalf("create: %+v", reqs[1])
	}
	if canonical(t, reqs[1].Body) != canonical(t, javaMapping) {
		t.Errorf("mapping differs:\n%s\n%s", reqs[1].Body, javaMapping)
	}
}

func TestMigrateUpdatesMappingOfExistingIndex(t *testing.T) {
	f := newFakeES(t)
	c := clientFor(t, f, true)
	if err := c.Migrate(); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != "PUT" || r.Path != "/pastefy_pastes/_mapping" {
		t.Fatalf("got %+v", r)
	}
	var full map[string]map[string]any
	json.Unmarshal([]byte(javaMapping), &full)
	want, _ := json.Marshal(full["mappings"])
	if canonical(t, r.Body) != canonical(t, string(want)) {
		t.Errorf("mapping differs: %s", r.Body)
	}
}

func TestUsernamePasswordAuth(t *testing.T) {
	f := newFakeES(t)
	cfg := config.New()
	cfg.Set("elasticsearch.url", f.URL)
	cfg.Set("elasticsearch.user", "elastic")
	cfg.Set("elasticsearch.password", "pw")
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.last(t).Auth, "Basic ") {
		t.Errorf("expected basic auth, got %q", f.last(t).Auth)
	}
}

func TestStorePasteSendsJavaDocument(t *testing.T) {
	f := newFakeES(t)
	a := testapp.New(t, nil)
	c := clientFor(t, f, true)
	u := testapp.User(t, a, "cbXYxTur", "esuser")
	p := testapp.Paste(t, a, "UJPJk2V6", "hello.py", "print(1)", u)
	a.DB.Insert("paste_tags", &store.PasteTag{Paste: store.Ptr(p.Key), Tag: store.Ptr("python")})
	x := &Index{C: c, Store: a.Store}
	x.StorePaste(p)
	r := f.last(t)
	if r.Method != "PUT" || r.Path != "/pastefy_pastes/_doc/1" {
		t.Fatalf("got %+v", r)
	}
	// Recorded from the Java server (times differ: the Java paste had milliseconds)
	want := `{"id":1,"key":"UJPJk2V6","title":"hello.py","content":"print(1)","userId":"cbXYxTur","encrypted":false,"type":"PASTE","visibility":"PUBLIC","createdAt":1798590069000,"updatedAt":1798590069000,"storageType":"DATABASE","version":1,"engagementScore":0,"tags":["python"],"starCount":0,"starredBy":[],"user":{"id":"cbXYxTur","name":"esuser","uniqueName":"esuser","authId":"esuser","authProvider":"LOCAL","type":"USER","createdAt":1798590069000,"updatedAt":1798590069000}}`
	if canonical(t, r.Body) != canonical(t, want) {
		t.Errorf("document differs:\n got %s\nwant %s", r.Body, want)
	}
	var indexed bool
	a.DB.Get(&indexed, "SELECT `indexed_in_elastic` FROM `pastefy_pastes` WHERE `id` = 1")
	if !indexed {
		t.Error("paste not marked as indexed")
	}
}

func TestUpdateScripts(t *testing.T) {
	f := newFakeES(t)
	a := testapp.New(t, nil)
	c := clientFor(t, f, true)
	u := testapp.User(t, a, "cbXYxTur", "esuser")
	p := testapp.Paste(t, a, "UJPJk2V6", "hello.py", "print(1)", u)
	x := &Index{C: c, Store: a.Store}
	a.Store.Search = x

	a.DB.Insert("paste_stars", &store.PasteStar{Paste: store.Ptr(p.Key), UserID: store.Ptr(u.ID)})
	x.AddStar(p, u)
	r := f.last(t)
	want := `{"script":{"source":"ctx._source.starCount = params.starCount; if (ctx._source.starredBy == null) { ctx._source.starredBy = []; } ctx._source.starredBy.add(params.userId);","params":{"starCount":1,"userId":"cbXYxTur"}}}`
	if r.Path != "/pastefy_pastes/_update/1" || canonical(t, r.Body) != canonical(t, want) {
		t.Errorf("add star: %+v", r)
	}

	a.DB.Exec("DELETE FROM `pastefy_paste_stars`")
	x.RemoveStar(p, u)
	r = f.last(t)
	want = `{"script":{"source":"if (ctx._source.starredBy != null) { int idx = ctx._source.starredBy.indexOf(params.userId);if (idx != -1) {    ctx._source.starredBy.remove(idx);}} ctx._source.starCount = params.starCount;","params":{"starCount":0,"userId":"cbXYxTur"}}}`
	if r.Path != "/pastefy_pastes/_update/1" || canonical(t, r.Body) != canonical(t, want) {
		t.Errorf("remove star: %+v", r)
	}

	a.Store.AddInterest(p, 20)
	r = f.last(t)
	want = `{"query":{"term":{"id":{"value":"1"}}},"script":{"source":"ctx._source.engagementScore = params.engagementScore","params":{"engagementScore":20}}}`
	if r.Path != "/pastefy_pastes/_update_by_query" || canonical(t, r.Body) != canonical(t, want) {
		t.Errorf("engagement: %+v", r)
	}

	a.DB.Insert("paste_tags", &store.PasteTag{Paste: store.Ptr(p.Key), Tag: store.Ptr("a")})
	a.DB.Insert("paste_tags", &store.PasteTag{Paste: store.Ptr(p.Key), Tag: store.Ptr("b")})
	x.UpdateTags(p)
	r = f.last(t)
	// The Java server named the parameter "engagementScore" here (a bug that cleared the tags); see UpdateTags
	want = `{"query":{"term":{"id":{"value":"1"}}},"script":{"source":"ctx._source.tags = params.tags","params":{"tags":["a","b"]}}}`
	if canonical(t, r.Body) != canonical(t, want) {
		t.Errorf("tags: %s", r.Body)
	}

	x.DeletePaste(p)
	if r := f.last(t); r.Method != "DELETE" || r.Path != "/pastefy_pastes/_doc/1" {
		t.Errorf("delete: %+v", r)
	}
	if n, err := c.Count(); err != nil || n != 7 {
		t.Errorf("count = %d, %v", n, err)
	}
}

func params(filters map[string]any, search string, tags []string, sort string, page, limit int) *pastes.ListParams {
	p := &pastes.ListParams{}
	p.Filters, p.Search, p.FilterTags, p.Sort, p.Page, p.PageLimit = filters, search, tags, sort, page, limit
	return p
}

func guardFor(user string) []any {
	return []any{map[string]any{"userId": user}, map[string]any{"starredBy": user}, map[string]any{"visibility": "PUBLIC"}}
}

// The expected bodies were recorded from the Java server for the same lists.
func TestBuildSearchMatchesJava(t *testing.T) {
	cases := []struct {
		name string
		p    *pastes.ListParams
		want string
	}{
		{
			"search, tags and guard",
			params(map[string]any{"$or": guardFor("cbXYxTur")}, "hello", []string{"python", "x"}, "title", 2, 5),
			`{"from":5,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{"minimum_should_match":"1","should":[{"bool":{"must":[{"term":{"userId":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"starredBy":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"visibility":{"value":"PUBLIC"}}}]}}]}}]}}],"must":[{"terms":{"tags":["python","x"]}},{"multi_match":{"fields":["title^3","content","user.name","user.uniqueName"],"fuzziness":"2","max_expansions":30,"minimum_should_match":"1","prefix_length":0,"query":"hello"}}]}},"size":5,"sort":[{"title":{"order":"desc"}}]}`,
		},
		{
			"public latest",
			params(map[string]any{"visibility": "PUBLIC", "$or": []any{map[string]any{"visibility": "PUBLIC"}}}, "", nil, "createdAt", 1, 50),
			`{"from":0,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{"minimum_should_match":"1","must":[{"term":{"visibility":{"value":"PUBLIC"}}}],"should":[{"bool":{"must":[{"term":{"visibility":{"value":"PUBLIC"}}}]}}]}}]}}]}},"size":50,"sort":[{"createdAt":{"order":"desc"}}]}`,
		},
		{
			"trending",
			params(map[string]any{"visibility": "PUBLIC", "encrypted": "false", "$or": []any{map[string]any{"visibility": "PUBLIC"}}}, "", nil, "engagementScore", 1, 50),
			`{"from":0,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{"minimum_should_match":"1","must":[{"term":{"visibility":{"value":"PUBLIC"}}},{"term":{"encrypted":{"value":"false"}}}],"should":[{"bool":{"must":[{"term":{"visibility":{"value":"PUBLIC"}}}]}}]}}]}}]}},"size":50,"sort":[{"engagementScore":{"order":"desc"}}]}`,
		},
		{
			"operators",
			params(map[string]any{
				"createdAt": map[string]any{"$gte": "1767225600000"},
				"title":     map[string]any{"$null": true},
				"folder":    map[string]any{"$notNull": float64(1)},
				"type":      map[string]any{"$ne": "FILE"},
				"$or":       guardFor("cbXYxTur"),
			}, "", nil, "+title", 1, 50),
			`{"from":0,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{"minimum_should_match":"1","must":[{"range":{"createdAt":{"gte":"1767225600000"}}},{"exists":{"field":"folder"}}],"must_not":[{"exists":{"field":"title"}},{"term":{"type":{"value":"FILE"}}}],"should":[{"bool":{"must":[{"term":{"userId":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"starredBy":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"visibility":{"value":"PUBLIC"}}}]}}]}}]}}]}},"size":50,"sort":[{"title":{"order":"asc"}}]}`,
		},
		{
			"filter[] group",
			params(map[string]any{
				"$and": map[string]any{"visibility": "PUBLIC", "version": map[string]any{"$lt": "5"}},
				"$or":  guardFor("cbXYxTur"),
			}, "", nil, "createdAt", 1, 50),
			`{"from":0,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{"minimum_should_match":"1","must":[{"bool":{"must":[{"range":{"version":{"lt":"5"}}},{"term":{"visibility":{"value":"PUBLIC"}}}]}}],"should":[{"bool":{"must":[{"term":{"userId":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"starredBy":{"value":"cbXYxTur"}}}]}},{"bool":{"must":[{"term":{"visibility":{"value":"PUBLIC"}}}]}}]}}]}}]}},"size":50,"sort":[{"createdAt":{"order":"desc"}}]}`,
		},
		{
			"admin (empty guard)",
			params(map[string]any{"$or": []any{}}, "", nil, "createdAt", 1, 10),
			`{"from":0,"query":{"bool":{"filter":[{"bool":{"must":[{"bool":{}}]}}]}},"size":10,"sort":[{"createdAt":{"order":"desc"}}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := BuildSearch(tc.p)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(body)
			if canonical(t, string(got)) != canonical(t, tc.want) {
				t.Errorf("\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestBuildSearchDatesAndSorts(t *testing.T) {
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	body, _ := BuildSearch(params(map[string]any{"createdAt": map[string]any{"$gt": ts.Format(time.RFC3339)}}, "", nil, "createdAt,+title", 1, 10))
	got, _ := json.Marshal(body)
	if !strings.Contains(string(got), `"gt":"1767225600000"`) {
		t.Errorf("date not converted to epoch milliseconds: %s", got)
	}
	if !strings.Contains(string(got), `"sort":[{"createdAt":{"order":"desc"}},{"title":{"order":"asc"}}]`) {
		t.Errorf("sort: %s", got)
	}
	// Non-date fields keep their value
	if rangeValue("version", "2026-01-01 00:00:00") != "2026-01-01 00:00:00" {
		t.Error("non-date field changed")
	}
	// filter[$or][0][...] style groups (objects with numeric keys) are lists
	b := &boolQuery{}
	if err := buildBool(map[string]any{"$or": map[string]any{"1": map[string]any{"title": "2"}, "0": map[string]any{"title": "1"}}}, b); err != nil {
		t.Fatal(err)
	}
	if len(b.should) != 2 {
		t.Errorf("should = %v", b.should)
	}
	if err := buildBool(map[string]any{"$and": []any{"x"}}, &boolQuery{}); err == nil {
		t.Error("expected an error for a group of non-objects")
	}
}

func TestSearchPastesBuildsJavaResponses(t *testing.T) {
	f := newFakeES(t)
	a := testapp.New(t, nil)
	c := clientFor(t, f, true)
	u := testapp.User(t, a, "cbXYxTur", "esuser")
	testapp.Paste(t, a, "UJPJk2V6", "hello.py", "print(1)", u) // the hit is shown only while it matches the database
	f.hits = `[{"_index":"pastefy_pastes","_id":"1","_source":{"id":1,"key":"UJPJk2V6","title":"hello.py","content":"` + strings.Repeat("x", 310) + `","userId":"cbXYxTur","encrypted":false,"type":"PASTE","visibility":"PUBLIC","createdAt":1798590069936,"updatedAt":1798590069936,"storageType":"DATABASE","version":1,"engagementScore":0,"tags":["python"],"starCount":0,"starredBy":[],"user":{"id":"cbXYxTur","name":"esuser","uniqueName":"esuser","eMail":"es@example.com","authId":"esuser","authProvider":"LOCAL","type":"USER","createdAt":1798590069000,"updatedAt":1798590069000}}}]`
	s := &Searcher{App: a, C: c}
	p := params(map[string]any{}, "", nil, "createdAt", 1, 10)
	p.ShortenContent = true
	list, err := s.SearchPastes(nil, p)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(list)
	want := `[{"exists":true,"id":"UJPJk2V6","content":"` + strings.Repeat("x", 300) + `...","title":"hello.py","encrypted":false,"user_id":"cbXYxTur","visibility":"PUBLIC","raw_url":"http://localhost:1234/UJPJk2V6/raw","type":"PASTE","created_at":"2026-12-30T00:21:09.936Z","user":{"id":"cbXYxTur","name":"esuser","display_name":"esuser"}}]`
	if string(got) != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestMillisReadsOtherForms(t *testing.T) {
	var d Doc
	if err := json.Unmarshal([]byte(`{"createdAt":"2026-12-30T00:21:09Z","updatedAt":"1798590069000"}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.CreatedAt.UnixMilli() != 1798590069000 || d.UpdatedAt.UnixMilli() != 1798590069000 {
		t.Errorf("got %v %v", d.CreatedAt, d.UpdatedAt)
	}
}

// TestSearchRefusesPrivateFields checks that a list can't filter or sort on the owner's email, sign-in ID or
// provider in the index, which let anyone find which account an email address belongs to.
func TestSearchRefusesPrivateFields(t *testing.T) {
	for _, f := range []string{"user.eMail", "user.authId", "user.authProvider", "user", "nope"} {
		if _, err := BuildSearch(params(map[string]any{f: "x"}, "", nil, "", 1, 10)); err == nil {
			t.Errorf("filter on %s accepted", f)
		}
		if _, err := BuildSearch(params(map[string]any{"$or": []any{map[string]any{f: map[string]any{"$notNull": true}}}}, "", nil, "", 1, 10)); err == nil {
			t.Errorf("nested filter on %s accepted", f)
		}
		if _, err := BuildSearch(params(map[string]any{}, "", nil, "+"+f, 1, 10)); err == nil {
			t.Errorf("sort on %s accepted", f)
		}
	}
	body, err := BuildSearch(params(map[string]any{"user.uniqueName": "alice", "created_at": map[string]any{"$notNull": true}}, "", nil, "created_at", 1, 10))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(body)
	if !strings.Contains(string(got), `"user.uniqueName"`) || !strings.Contains(string(got), `{"createdAt":{"order":"desc"}}`) {
		t.Errorf("allowed fields: %s", got)
	}
}

// TestSearchDropsStaleHits checks that search hits for deleted, expired, Private-now or edited pastes are left
// out, and that the index is told to refresh them, so a stale index can't show them to anyone.
func TestSearchDropsStaleHits(t *testing.T) {
	f := newFakeES(t)
	a := testapp.New(t, nil)
	c := clientFor(t, f, true)
	x := &Index{C: c, Store: a.Store}
	a.Store.Search = x
	u := testapp.User(t, a, "cbXYxTur", "esuser")
	keep := testapp.Paste(t, a, "KEEPkeep", "keep", "k", u)
	private := testapp.Paste(t, a, "PRIVpriv", "was public", "secret", u)
	a.DB.Exec("UPDATE `pastefy_pastes` SET `visibility` = 'PRIVATE' WHERE `id` = ?", private.ID)
	edited := testapp.Paste(t, a, "EDITedit", "edited", "new text", u)
	a.DB.Exec("UPDATE `pastefy_pastes` SET `version` = 5 WHERE `id` = ?", edited.ID)
	expired := testapp.Paste(t, a, "EXPIexpi", "expired", "old", u)
	a.DB.Exec("UPDATE `pastefy_pastes` SET `expire_at` = ? WHERE `id` = ?", time.Now().Add(-time.Hour), expired.ID)
	hit := func(id int, key, vis string) string {
		return `{"_source":{"id":` + strconv.Itoa(id) + `,"key":"` + key + `","title":"t","content":"old text","userId":"cbXYxTur","encrypted":false,"type":"PASTE","visibility":"` + vis + `","version":1}}`
	}
	f.hits = "[" + strings.Join([]string{hit(keep.ID, keep.Key, "PUBLIC"), hit(private.ID, private.Key, "PUBLIC"),
		hit(edited.ID, edited.Key, "PUBLIC"), hit(expired.ID, expired.Key, "PUBLIC"), hit(99, "GONEgone", "PUBLIC")}, ",") + "]"

	list, err := (&Searcher{App: a, C: c}).SearchPastes(nil, params(map[string]any{}, "", nil, "", 1, 10))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != keep.Key {
		got := []string{}
		for _, p := range list {
			got = append(got, p.ID)
		}
		t.Fatalf("hits shown: %v, want only %s", got, keep.Key)
	}
	// The private and edited pastes are indexed again, and the deleted and expired ones removed
	want := []string{"PUT /pastefy_pastes/_doc/" + strconv.Itoa(private.ID), "PUT /pastefy_pastes/_doc/" + strconv.Itoa(edited.ID),
		"DELETE /pastefy_pastes/_doc/" + strconv.Itoa(expired.ID), "DELETE /pastefy_pastes/_doc/99"}
	deadline := time.Now().Add(5 * time.Second)
	for _, w := range want {
		for !f.saw(w) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !f.saw(w) {
			t.Errorf("index request %q not sent", w)
		}
	}
}

func (f *fakeES) fail(method string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failMethod, f.failStatus = method, status
}

// TestFailedIndexCallsAreRetried checks that a failed index leaves the paste unmarked, that an index of an older
// version doesn't mark a newer one, that a failed removal is kept, and that the minute retry finishes both.
func TestFailedIndexCallsAreRetried(t *testing.T) {
	f := newFakeES(t)
	a := testapp.New(t, nil)
	c := clientFor(t, f, true)
	x := &Index{C: c, Store: a.Store}
	u := testapp.User(t, a, "cbXYxTur", "esuser")
	p := testapp.Paste(t, a, "UJPJk2V6", "hello.py", "print(1)", u)
	indexed := func(id int) bool {
		var v bool
		a.DB.Get(&v, "SELECT `indexed_in_elastic` FROM `pastefy_pastes` WHERE `id` = ?", id)
		return v
	}

	f.fail("PUT", 503)
	x.StorePaste(p)
	if indexed(p.ID) {
		t.Fatal("a failed index marked the paste as indexed")
	}
	f.fail("", 0)

	// An index of version 1 doesn't mark the paste once version 2 is saved
	a.DB.Exec("UPDATE `pastefy_pastes` SET `version` = 2 WHERE `id` = ?", p.ID)
	old := *p
	old.Version = store.Ptr(1)
	x.StorePaste(&old)
	if indexed(p.ID) {
		t.Fatal("an index of an older version marked the paste as indexed")
	}

	// A failed removal is kept; a 404 counts as removed
	f.fail("DELETE", 503)
	x.DeletePaste(&store.Paste{ID: 77})
	f.fail("DELETE", 404)
	x.DeletePaste(&store.Paste{ID: 78})
	var pending []int
	a.DB.Select(&pending, "SELECT `paste_id` FROM `pastefy_elastic_pending_deletes`")
	if len(pending) != 1 || pending[0] != 77 {
		t.Fatalf("pending removals = %v, want [77]", pending)
	}
	f.fail("", 0)

	// The retry skips pastes changed in the last minute, then indexes the rest and removes what's pending
	a.DB.Exec("UPDATE `pastefy_pastes` SET `updated_at` = ? WHERE `id` = ?", store.Now(), p.ID)
	x.RetryPending()
	if indexed(p.ID) {
		t.Error("the retry indexed a paste changed less than a minute ago")
	}
	a.DB.Exec("UPDATE `pastefy_pastes` SET `updated_at` = ? WHERE `id` = ?", store.Now().Add(-2*time.Minute), p.ID)
	x.RetryPending()
	if !indexed(p.ID) {
		t.Error("the retry didn't index the paste")
	}
	if !f.saw("DELETE /pastefy_pastes/_doc/77") {
		t.Error("the retry didn't remove paste 77")
	}
	pending = nil
	a.DB.Select(&pending, "SELECT `paste_id` FROM `pastefy_elastic_pending_deletes`")
	if len(pending) != 0 {
		t.Errorf("pending removals left: %v", pending)
	}
}
