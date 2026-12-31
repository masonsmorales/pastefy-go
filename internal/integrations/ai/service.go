package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/jobs"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// PromptVersion is stored with each summary; a summary written with another version is generated again.
const PromptVersion = 1

var validTag = regexp.MustCompile(`^[a-z0-9-]{1,30}$`)

// Service is the AI integration: it implements app.AIService and store.AIHooks.
type Service struct {
	store    *store.Store
	provider Provider
	jobs     *jobs.Service

	threshold     int           // AI_ENGAGEMENT_THRESHOLD (default 100, at least 1)
	sweeper       bool          // AI_JOB_SWEEPER_ENABLED
	sweepInterval time.Duration // AI_JOB_SWEEP_INTERVAL_MILLIS (default 5 min, at least 1 min)
}

// Options are the settings of the AI service.
type Options struct {
	EngagementThreshold int
	SweeperEnabled      bool
	SweepInterval       time.Duration
}

// OptionsFrom reads AI_ENGAGEMENT_THRESHOLD and the sweeper settings with the Java server's defaults and limits.
func OptionsFrom(a *app.App) Options {
	return Options{
		EngagementThreshold: max(1, a.Cfg.Int("ai.engagement.threshold", 100)),
		SweeperEnabled:      a.Cfg.Bool("ai.jobs.sweeperenabled", false),
		SweepInterval:       time.Duration(max(60000, a.Cfg.Int("ai.jobs.sweepintervalmillis", 300000))) * time.Millisecond,
	}
}

// NewService wires the provider to the job queue and registers the PASTE_AI_INFO job handler.
func NewService(s *store.Store, provider Provider, js *jobs.Service, o Options) *Service {
	svc := &Service{store: s, provider: provider, jobs: js, threshold: max(1, o.EngagementThreshold),
		sweeper: o.SweeperEnabled, sweepInterval: o.SweepInterval}
	js.Register(store.JobTypePasteAIInfo, svc.handle)
	return svc
}

// Start runs the job workers and, when AI_JOB_SWEEPER_ENABLED is true, the sweeper that queues every eligible paste.
func (s *Service) Start(ctx context.Context) {
	s.jobs.Start(ctx)
	if s.sweeper {
		go jobs.Every(ctx, 0, s.sweepInterval, s.sweep)
	}
}

// Provider returns the provider in use.
func (s *Service) Provider() Provider { return s.provider }

func genCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), requestTimeout)
}

// cutUTF16 keeps the first n UTF-16 code units of s, as Java's substring did, without splitting a character.
func cutUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if utf16.RuneLen(r) == 2 {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}

func userPrompt(p *store.Paste, contents string) string {
	title := "null"
	if p.Title != nil {
		title = *p.Title
	}
	return "Title: " + title + "\n\nContent preview:\n" + contents
}

var fence = regexp.MustCompile("(?s)^```[a-zA-Z]*\\s*(.*?)\\s*```$")

// parseObject reads the model's JSON answer. A Markdown code fence around it is removed first.
func parseObject(answer string) (map[string]any, error) {
	answer = strings.TrimSpace(answer)
	if m := fence.FindStringSubmatch(answer); m != nil {
		answer = m[1]
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(answer), &obj); err != nil {
		return nil, fmt.Errorf("the AI answer isn't a JSON object: %w", err)
	}
	if obj == nil {
		return nil, errors.New("the AI answer isn't a JSON object")
	}
	return obj, nil
}

// str reads a string field like the Java AbstractObject.string(key, default): numbers and booleans become text.
func str(obj map[string]any, key, def string) string {
	switch v := obj[key].(type) {
	case nil:
		return def
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func num(obj map[string]any, key string, def int) int {
	switch v := obj[key].(type) {
	case float64:
		return int(v)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return int(f)
		}
	}
	return def
}

// GenerateTags suggests tags, a file name and an extension for a new paste from its title and first 500
// characters.
func (s *Service) GenerateTags(p *store.Paste) (app.AITags, error) {
	contents := cutUTF16(s.store.Content(p, true), 500)
	ctx, cancel := genCtx()
	defer cancel()
	answer, err := s.provider.Generate(ctx, tagsSystemPrompt, userPrompt(p, contents))
	if err != nil {
		return app.AITags{}, err
	}
	obj, err := parseObject(answer)
	if err != nil {
		return app.AITags{}, err
	}
	raw, ok := obj["tags"].([]any)
	if !ok {
		return app.AITags{}, errors.New("the AI answer has no tags")
	}
	out := app.AITags{Tags: []string{}, FileName: str(obj, "file_name", ""), FileExtension: str(obj, "file_extension", "")}
	for _, t := range raw {
		if t, ok := t.(string); ok {
			out.Tags = append(out.Tags, t)
		}
	}
	return out, nil
}

// GenerateTagDescription writes the description of a new tag page.
func (s *Service) GenerateTagDescription(t *store.TagListing) (string, error) {
	ctx, cancel := genCtx()
	defer cancel()
	return s.provider.Generate(ctx, tagDescriptionSystemPrompt, "Tag: "+t.Tag)
}

// EnqueueAnalysis queues a summary of the paste even when it isn't eligible (POST /api/v2/paste/{id}/ai-analysis).
func (s *Service) EnqueueAnalysis(p *store.Paste) { s.enqueue(p, true) }

// EnqueueIfEligible queues a summary of a public, unencrypted text paste whose engagement score reached
// AI_ENGAGEMENT_THRESHOLD, unless its current summary is up to date.
func (s *Service) EnqueueIfEligible(p *store.Paste) { s.enqueue(p, false) }

func (s *Service) enqueue(p *store.Paste, force bool) {
	if p == nil || (!force && !s.eligible(p)) {
		return
	}
	version := store.Deref(p.Version)
	if !force && s.isCurrent(s.store.AIInfo(p), version) {
		return
	}
	if err := s.jobs.Enqueue(store.JobTypePasteAIInfo, p.ID, version, PromptVersion); err != nil {
		log.Printf("WARNING: queuing the AI summary of paste %s failed: %v", p.Key, err)
	}
}

func (s *Service) eligible(p *store.Paste) bool {
	return p != nil && p.IsPublic() && !p.IsEncrypted() && !p.IsFile() && s.store.EngagementScore(p) >= s.threshold
}

func (s *Service) isCurrent(info *store.PasteAIInfo, version int) bool {
	return info != nil &&
		store.Deref(info.SourcePasteVersion) == version &&
		store.Deref(info.PromptVersion) == PromptVersion &&
		store.Deref(info.Provider) == s.provider.Name() &&
		store.Deref(info.Model) == s.provider.Model()
}

// sweep queues every eligible paste whose engagement reached the threshold.
func (s *Service) sweep() {
	var ids []int
	if err := s.store.DB.Select(&ids, "SELECT `paste_id` FROM `pastefy_public_paste_engagements` WHERE `score` >= ? AND `paste_id` IS NOT NULL", s.threshold); err != nil {
		log.Printf("WARNING: Unable to enqueue eligible pastes for AI metadata generation: %v", err)
		return
	}
	for _, id := range ids {
		s.EnqueueIfEligible(s.store.PasteByID(id))
	}
}

// handle runs a PASTE_AI_INFO job: it generates the summary for the version the job was queued for. When the paste
// changed in the meantime, a job for the new version is queued instead.
func (s *Service) handle(job *store.BackgroundJob) error {
	id := store.Deref(job.EntityID)
	p := s.store.PasteByID(id)
	if p == nil {
		return fmt.Errorf("paste %d doesn't exist", id)
	}
	version := store.Deref(p.Version)
	if version != store.Deref(job.SourceVersion) {
		s.EnqueueIfEligible(p)
		return nil
	}
	if s.isCurrent(s.store.AIInfo(p), version) {
		return nil
	}
	contents := cutUTF16(s.store.Content(p, true), 1000)
	ctx, cancel := genCtx()
	defer cancel()
	answer, err := s.provider.Generate(ctx, infoSystemPrompt, userPrompt(p, contents))
	if err != nil {
		return err
	}
	generated, err := parseObject(answer)
	if err != nil {
		return err
	}
	fresh := s.store.PasteByID(id)
	if fresh == nil {
		return fmt.Errorf("paste %d doesn't exist", id)
	}
	if store.Deref(fresh.Version) != version {
		s.EnqueueIfEligible(fresh)
		return nil
	}
	return s.saveInfo(fresh, generated)
}

// Warning is one entry of a summary's warnings.
type Warning struct {
	Description string `json:"description"`
	Severity    int    `json:"severity"`
}

// SanitizeTags keeps up to 8 distinct, lower-cased tags made of a-z, 0-9 and hyphens (1 to 30 characters).
func SanitizeTags(source any) []string {
	tags := []string{}
	seen := map[string]bool{}
	list, _ := source.([]any)
	for _, v := range list {
		t, ok := v.(string)
		if !ok {
			continue
		}
		t = strings.ToLower(strings.TrimSpace(t))
		if !validTag.MatchString(t) || seen[t] {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
		if len(tags) == 8 {
			break
		}
	}
	return tags
}

// SanitizeWarnings keeps the first 10 entries that are objects, drops those without a description, cuts
// descriptions to 300 characters and clamps the severity to 1..10.
func SanitizeWarnings(source any) []Warning {
	warnings := []Warning{}
	list, _ := source.([]any)
	n := 0
	for _, v := range list {
		obj, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if n++; n > 10 {
			break
		}
		desc := cutUTF16(strings.TrimSpace(str(obj, "description", "")), 300)
		if desc == "" {
			continue
		}
		warnings = append(warnings, Warning{Description: desc, Severity: max(1, min(10, num(obj, "severity", 1)))})
	}
	return warnings
}

func (s *Service) saveInfo(p *store.Paste, generated map[string]any) error {
	tags := SanitizeTags(generated["tags"])
	warnings := SanitizeWarnings(generated["system_warnings"])
	maxSeverity := 0
	for _, w := range warnings {
		maxSeverity = max(maxSeverity, w.Severity)
	}
	tagsJSON, _ := json.Marshal(tags)
	warningsJSON, _ := json.Marshal(warnings)
	dangerous, _ := generated["dangerous"].(bool)
	var suggested *string
	if f := strings.TrimSpace(str(generated, "suggested_filename", "")); f != "" {
		f = cutUTF16(f, 255)
		suggested = &f
	}
	now := store.Now()
	existing := s.store.AIInfo(p)
	info := existing
	if info == nil {
		info = &store.PasteAIInfo{PasteID: p.ID, CreatedAt: now}
	}
	info.SourcePasteVersion = store.Ptr(store.Deref(p.Version))
	info.PromptVersion = store.Ptr(PromptVersion)
	info.Provider = store.Ptr(s.provider.Name())
	info.Model = store.Ptr(s.provider.Model())
	info.Description = store.Ptr(cutUTF16(strings.TrimSpace(str(generated, "description", "")), 500))
	info.TagsJSON = store.Ptr(string(tagsJSON))
	info.WarningsJSON = store.Ptr(string(warningsJSON))
	info.Dangerous = store.Ptr(dangerous)
	info.MaxSeverity = store.Ptr(maxSeverity)
	info.SuggestedFilename = suggested
	info.GeneratedAt = &now
	info.UpdatedAt = now
	if existing != nil {
		return s.store.DB.Update("paste_ai_info", info)
	}
	return s.store.DB.Insert("paste_ai_info", info)
}
