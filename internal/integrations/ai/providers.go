// Package ai adds the optional AI features: tags and a file name for new pastes, a summary with warnings for popular
// public pastes (run as background jobs), and descriptions for new tags. It is a port of the Java server's PasteAI,
// AnthropicAIProvider, GoogleGenAIProvider and PasteAIInfoService, with the same prompts and settings
// (AI_PROVIDER, AI_MODEL, AI_ANTHROPIC_TOKEN, AI_GOOGLE_TOKEN).
package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"google.golang.org/genai"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

// Provider generates text from a system prompt and a user prompt.
type Provider interface {
	Generate(ctx context.Context, systemPrompt, userPrompt string) (string, error)
	Name() string
	Model() string
}

// Default models, as in the Java server.
const (
	DefaultAnthropicModel = "claude-3-haiku-20240307"
	DefaultGoogleModel    = "gemini-2.5-flash-lite"
	maxTokens             = 512
	requestTimeout        = 2 * time.Minute
)

// Anthropic calls the Claude Messages API.
type Anthropic struct {
	client anthropic.Client
	model  string
}

// NewAnthropic creates the provider; extra options (such as a base URL in tests) are passed to the SDK.
func NewAnthropic(token, model string, opts ...option.RequestOption) *Anthropic {
	if model == "" {
		model = DefaultAnthropicModel
	}
	opts = append([]option.RequestOption{option.WithAPIKey(token)}, opts...)
	return &Anthropic{client: anthropic.NewClient(opts...), model: model}
}

// Generate sends one user message with the system prompt and returns the text blocks of the answer, one per line.
func (a *Anthropic) Generate(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	msg, err := a.client.Messages.New(ctx, anthropic.MessageNewParams{
		MaxTokens: maxTokens,
		Model:     anthropic.Model(a.model),
		System:    []anthropic.TextBlockParam{{Text: systemPrompt}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(userPrompt))},
	})
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(msg.Content))
	for _, block := range msg.Content {
		if block.Type != "text" {
			return "", fmt.Errorf("unexpected %s block in the answer", block.Type)
		}
		parts = append(parts, block.Text)
	}
	return strings.Join(parts, "\n"), nil
}

// Name is "anthropic".
func (a *Anthropic) Name() string { return "anthropic" }

// Model is the model in use.
func (a *Anthropic) Model() string { return a.model }

// Google calls the Gemini API.
type Google struct {
	client *genai.Client
	model  string
}

// NewGoogle creates the provider; baseURL is empty except in tests.
func NewGoogle(token, model, baseURL string) (*Google, error) {
	if model == "" {
		model = DefaultGoogleModel
	}
	cc := &genai.ClientConfig{APIKey: token, Backend: genai.BackendGeminiAPI}
	if baseURL != "" {
		cc.HTTPOptions.BaseURL = baseURL
	}
	client, err := genai.NewClient(context.Background(), cc)
	if err != nil {
		return nil, err
	}
	return &Google{client: client, model: model}, nil
}

// Generate asks for a JSON answer with temperature 0.1 and returns its text.
func (g *Google) Generate(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	temp := float32(0.1)
	res, err := g.client.Models.GenerateContent(ctx, g.model, genai.Text(userPrompt), &genai.GenerateContentConfig{
		Temperature:       &temp,
		MaxOutputTokens:   maxTokens,
		ResponseMIMEType:  "application/json",
		SystemInstruction: genai.NewContentFromText(systemPrompt, genai.RoleUser),
	})
	if err != nil {
		return "", err
	}
	return res.Text(), nil
}

// Name is "google".
func (g *Google) Name() string { return "google" }

// Model is the model in use.
func (g *Google) Model() string { return g.model }

func hasToken(cfg *config.Config, key string) bool {
	return cfg.Has(key) && strings.TrimSpace(cfg.Get(key, "")) != ""
}

// ErrNotConfigured is returned by NewProvider when no AI provider is set up.
var ErrNotConfigured = errors.New("AI is not configured")

// NewProvider picks the provider from AI_PROVIDER, or from whichever token is set when AI_PROVIDER is empty
// (Anthropic first). It returns ErrNotConfigured when neither is set.
func NewProvider(cfg *config.Config) (Provider, error) {
	name := strings.ToLower(strings.TrimSpace(cfg.Get("ai.provider", "")))
	if name == "" {
		switch {
		case hasToken(cfg, "ai.antrophic.token"):
			name = "anthropic"
		case hasToken(cfg, "ai.google.token"):
			name = "google"
		default:
			return nil, ErrNotConfigured
		}
	}
	model := cfg.Get("ai.model", "")
	switch name {
	case "anthropic":
		if !hasToken(cfg, "ai.antrophic.token") {
			return nil, errors.New("AI_ANTHROPIC_TOKEN is required for the configured AI provider")
		}
		return NewAnthropic(cfg.Get("ai.antrophic.token", ""), model), nil
	case "google":
		if !hasToken(cfg, "ai.google.token") {
			return nil, errors.New("AI_GOOGLE_TOKEN is required for the configured AI provider")
		}
		return NewGoogle(cfg.Get("ai.google.token", ""), model, "")
	default:
		return nil, errors.New("Unsupported AI provider: " + name)
	}
}
