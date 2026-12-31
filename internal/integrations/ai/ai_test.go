package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/integrations/jobs"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// fakeProvider answers with a fixed text and records the prompts.
type fakeProvider struct {
	mu      sync.Mutex
	answer  string
	systems []string
	users   []string
}

func (f *fakeProvider) Generate(ctx context.Context, system, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.systems = append(f.systems, system)
	f.users = append(f.users, user)
	return f.answer, nil
}
func (f *fakeProvider) Name() string  { return "anthropic" }
func (f *fakeProvider) Model() string { return "test-model" }

func TestAnthropicRequestAndAnswer(t *testing.T) {
	var body map[string]any
	var path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.Path, r.Header.Get("X-Api-Key")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[{"type":"text","text":"{\"tags\":"},{"type":"text","text":"[]}"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":5}}`)
	}))
	defer srv.Close()
	p := NewAnthropic("tok", "", option.WithBaseURL(srv.URL), option.WithMaxRetries(0))
	out, err := p.Generate(context.Background(), "SYSTEM", "USER")
	if err != nil {
		t.Fatal(err)
	}
	if out != "{\"tags\":\n[]}" {
		t.Errorf("answer %q", out)
	}
	if path != "/v1/messages" || key != "tok" {
		t.Errorf("path %s key %q", path, key)
	}
	if body["model"] != "claude-3-haiku-20240307" || body["max_tokens"] != float64(512) {
		t.Errorf("body %v", body)
	}
	sys, _ := json.Marshal(body["system"])
	if string(sys) != `[{"text":"SYSTEM","type":"text"}]` {
		t.Errorf("system %s", sys)
	}
	msgs, _ := json.Marshal(body["messages"])
	if string(msgs) != `[{"content":[{"text":"USER","type":"text"}],"role":"user"}]` {
		t.Errorf("messages %s", msgs)
	}
	if p.Name() != "anthropic" || p.Model() != DefaultAnthropicModel {
		t.Error(p.Name(), p.Model())
	}
}

func TestGoogleRequestAndAnswer(t *testing.T) {
	var body map[string]any
	var path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.Path, r.Header.Get("X-Goog-Api-Key")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"tags\":[\"lang-go\"]}"}]},"finishReason":"STOP"}]}`)
	}))
	defer srv.Close()
	p, err := NewGoogle("gtok", "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Generate(context.Background(), "SYSTEM", "USER")
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"tags":["lang-go"]}` {
		t.Errorf("answer %q", out)
	}
	if !strings.HasSuffix(path, "/models/gemini-2.5-flash-lite:generateContent") || key != "gtok" {
		t.Errorf("path %s key %q", path, key)
	}
	cfg, _ := json.Marshal(body["generationConfig"])
	if string(cfg) != `{"maxOutputTokens":512,"responseMimeType":"application/json","temperature":0.1}` {
		t.Errorf("generationConfig %s", cfg)
	}
	sys, _ := json.Marshal(body["systemInstruction"])
	if !strings.Contains(string(sys), `"text":"SYSTEM"`) {
		t.Errorf("systemInstruction %s", sys)
	}
	contents, _ := json.Marshal(body["contents"])
	if string(contents) != `[{"parts":[{"text":"USER"}],"role":"user"}]` {
		t.Errorf("contents %s", contents)
	}
}

func TestNewProviderSelection(t *testing.T) {
	cfg := config.New()
	if _, err := NewProvider(cfg); err != ErrNotConfigured {
		t.Errorf("got %v", err)
	}
	cfg.Set("ai.google.token", "g")
	if p, err := NewProvider(cfg); err != nil || p.Name() != "google" {
		t.Errorf("google: %v %v", p, err)
	}
	cfg.Set("ai.antrophic.token", "a")
	cfg.Set("ai.model", "claude-x")
	if p, err := NewProvider(cfg); err != nil || p.Name() != "anthropic" || p.Model() != "claude-x" {
		t.Errorf("anthropic first: %v %v", p, err)
	}
	cfg = config.New()
	cfg.Set("ai.provider", "Anthropic ")
	if _, err := NewProvider(cfg); err == nil || err.Error() != "AI_ANTHROPIC_TOKEN is required for the configured AI provider" {
		t.Errorf("got %v", err)
	}
	cfg.Set("ai.provider", "openai")
	if _, err := NewProvider(cfg); err == nil || err.Error() != "Unsupported AI provider: openai" {
		t.Errorf("got %v", err)
	}
	cfg = config.New()
	cfg.Set("ai.antrophic.token", "  ")
	if _, err := NewProvider(cfg); err != ErrNotConfigured {
		t.Errorf("blank token: %v", err)
	}
}

func newTestService(t *testing.T, fp *fakeProvider, settings map[string]string) (*Service, *jobs.Service, *app.App) {
	a := testapp.New(t, settings)
	js := jobs.New(a.DB, jobs.Settings{Workers: 1, Lease: time.Minute, MaxAttempts: 3, RetryDelay: time.Minute})
	s := NewService(a.Store, fp, js, OptionsFrom(a))
	a.Store.AI = s
	return s, js, a
}

func TestGenerateTags(t *testing.T) {
	fp := &fakeProvider{answer: "```json\n{\"tags\":[\"lang-python\",3,\"script\"],\"file_name\":\"hello.py\",\"file_extension\":\"py\"}\n```"}
	s, _, a := newTestService(t, fp, nil)
	p := testapp.Paste(t, a, "k1", "", strings.Repeat("a", 600), nil)
	tags, err := s.GenerateTags(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tags.Tags, ",") != "lang-python,script" || tags.FileName != "hello.py" || tags.FileExtension != "py" {
		t.Errorf("got %+v", tags)
	}
	if fp.systems[0] != tagsSystemPrompt || fp.users[0] != "Title: \n\nContent preview:\n"+strings.Repeat("a", 500) {
		t.Errorf("prompt %q", fp.users[0])
	}
	fp.answer = `{"file_name":"x"}`
	if _, err := s.GenerateTags(p); err == nil {
		t.Error("expected an error without tags")
	}
}

func TestTagDescription(t *testing.T) {
	fp := &fakeProvider{answer: "Docker things."}
	s, _, _ := newTestService(t, fp, nil)
	d, err := s.GenerateTagDescription(&store.TagListing{Tag: "docker"})
	if err != nil || d != "Docker things." || fp.users[0] != "Tag: docker" || fp.systems[0] != tagDescriptionSystemPrompt {
		t.Errorf("%q %v %q", d, err, fp.users)
	}
}

func TestSanitize(t *testing.T) {
	var src []any
	json.Unmarshal([]byte(`["Lang-Go"," go ","go","bad tag","x_y",1,"a","b","c","d","e","f","g","h"]`), &src)
	if got := strings.Join(SanitizeTags(src), ","); got != "lang-go,go,a,b,c,d,e,f" {
		t.Errorf("tags %s", got)
	}
	var ws []any
	json.Unmarshal([]byte(`[{"description":" bad ","severity":42},"x",{"description":"","severity":5},{"description":"low","severity":-3},{"description":"str","severity":"7"},{"description":"none"}]`), &ws)
	got, _ := json.Marshal(SanitizeWarnings(ws))
	if string(got) != `[{"description":"bad","severity":10},{"description":"low","severity":1},{"description":"str","severity":7},{"description":"none","severity":1}]` {
		t.Errorf("warnings %s", got)
	}
	if cutUTF16("a😀b", 2) != "a" || cutUTF16("a😀b", 3) != "a😀" || cutUTF16("abc", 5) != "abc" {
		t.Error("cutUTF16")
	}
}

func TestEligibilityAndJob(t *testing.T) {
	fp := &fakeProvider{answer: `{"tags":["lang-python","Python","bad tag"],"description":"  Prints one.  ","system_warnings":[{"description":"curl | sh","severity":6}],"suggested_filename":" hello.py ","dangerous":false}`}
	s, js, a := newTestService(t, fp, map[string]string{"ai.engagement.threshold": "10"})
	st := a.Store
	p := testapp.Paste(t, a, "k1", "hello", "print(1)", nil)

	s.EnqueueIfEligible(p)
	if n := st.DB.Count("SELECT COUNT(*) FROM `pastefy_background_jobs`"); n != 0 {
		t.Fatal("queued below the threshold")
	}
	st.AddInterest(p, 10) // reaches the threshold and queues through the store hook
	if n := st.DB.Count("SELECT COUNT(*) FROM `pastefy_background_jobs` WHERE `key` = 'PASTE_AI_INFO:1:1:1'"); n != 1 {
		t.Fatal("not queued at the threshold")
	}
	js.PollOnce()
	deadline := time.Now().Add(5 * time.Second)
	for st.AIInfo(p) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	info := st.AIInfo(p)
	if info == nil {
		t.Fatal("no summary saved")
	}
	if store.Deref(info.Description) != "Prints one." || store.Deref(info.TagsJSON) != `["lang-python","python"]` ||
		store.Deref(info.WarningsJSON) != `[{"description":"curl | sh","severity":6}]` || store.Deref(info.MaxSeverity) != 6 ||
		store.Deref(info.SuggestedFilename) != "hello.py" || store.Deref(info.Provider) != "anthropic" ||
		store.Deref(info.Model) != "test-model" || store.Deref(info.SourcePasteVersion) != 1 || store.Deref(info.PromptVersion) != 1 ||
		info.GeneratedAt == nil || store.Deref(info.Dangerous) {
		t.Errorf("saved %+v", info)
	}
	if fp.systems[0] != infoSystemPrompt || fp.users[0] != "Title: hello\n\nContent preview:\nprint(1)" {
		t.Errorf("prompt %q", fp.users[0])
	}
	// Up to date: not queued again; forced: queued even so
	time.Sleep(50 * time.Millisecond)
	st.DB.Exec("DELETE FROM `pastefy_background_jobs`")
	s.EnqueueIfEligible(p)
	if n := st.DB.Count("SELECT COUNT(*) FROM `pastefy_background_jobs`"); n != 0 {
		t.Error("queued although the summary is current")
	}
	s.EnqueueAnalysis(p)
	if n := st.DB.Count("SELECT COUNT(*) FROM `pastefy_background_jobs`"); n != 1 {
		t.Error("forced analysis not queued")
	}
	// Private, encrypted and file pastes are never eligible
	priv := testapp.Paste(t, a, "k2", "x", "y", nil)
	priv.Visibility = store.Ptr(store.VisibilityPrivate)
	if s.eligible(priv) {
		t.Error("private paste eligible")
	}
}

func TestJobForChangedPasteQueuesNewVersion(t *testing.T) {
	fp := &fakeProvider{answer: `{"tags":[]}`}
	s, _, a := newTestService(t, fp, map[string]string{"ai.engagement.threshold": "1"})
	st := a.Store
	p := testapp.Paste(t, a, "k1", "hello", "print(1)", nil)
	st.AddInterest(p, 5)
	st.DB.Exec("UPDATE `pastefy_pastes` SET `version` = 2")
	if err := s.handle(&store.BackgroundJob{EntityID: store.Ptr(p.ID), SourceVersion: store.Ptr(1)}); err != nil {
		t.Fatal(err)
	}
	if len(fp.users) != 0 {
		t.Error("generated for an old version")
	}
	if n := st.DB.Count("SELECT COUNT(*) FROM `pastefy_background_jobs` WHERE `key` = 'PASTE_AI_INFO:1:2:1'"); n != 1 {
		t.Error("new version not queued")
	}
	if err := s.handle(&store.BackgroundJob{EntityID: store.Ptr(99), SourceVersion: store.Ptr(1)}); err == nil {
		t.Error("expected an error for a missing paste")
	}
	fp.answer = "not json"
	if err := s.handle(&store.BackgroundJob{EntityID: store.Ptr(p.ID), SourceVersion: store.Ptr(2)}); err == nil {
		t.Error("expected an error for a bad answer")
	}
}
