package app

import (
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// AIService is the optional AI integration (AI_PROVIDER with AI_ANTHROPIC_TOKEN or AI_GOOGLE_TOKEN).
type AIService interface {
	// GenerateTags suggests tags, a file name and a file extension for a new paste.
	GenerateTags(p *store.Paste) (AITags, error)
	// EnqueueAnalysis queues the paste for an AI summary (POST /api/v2/paste/{id}/ai-analysis).
	EnqueueAnalysis(p *store.Paste)
}

// AITags is what GenerateTags returns.
type AITags struct {
	Tags          []string
	FileName      string
	FileExtension string
}

// Analytics is the optional visit tracking (ANALYTICS_CLICKHOUSE_URL).
type Analytics interface {
	// Track records a visit of type "PAGE" or "RAW".
	Track(c *httpx.Ctx, p *store.Paste, visitor *store.User, visitType string)
}

// Visit types for Analytics.Track.
const (
	VisitPage = "PAGE"
	VisitRaw  = "RAW"
)
