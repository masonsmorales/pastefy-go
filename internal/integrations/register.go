// Package integrations connects the optional services: Elasticsearch (search), MinIO (S3 paste storage), Redis
// (content cache), AI (tags and summaries, run as background jobs) and ClickHouse analytics. Each one is only set up
// when its settings are present; without them the server runs on the database alone and logs nothing about them.
package integrations

import (
	"errors"
	"log"
	"os"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/ai"
	"github.com/masonsmorales/pastefy-go/internal/integrations/analytics"
	"github.com/masonsmorales/pastefy-go/internal/integrations/elastic"
	"github.com/masonsmorales/pastefy-go/internal/integrations/jobs"
	"github.com/masonsmorales/pastefy-go/internal/integrations/minio"
	"github.com/masonsmorales/pastefy-go/internal/integrations/redis"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
)

// services keeps what Register set up, for the CLI commands.
type services struct {
	elastic *elastic.Client
	index   *elastic.Index
	objects *minio.Objects
}

// exit stops the program; replaceable in tests.
var exit = os.Exit

// fatal logs a setup error that the Java server also stopped on, and exits.
func fatal(format string, args ...any) {
	log.Printf(format, args...)
	exit(1)
}

// Register adds this area's services, routes and commands.
func Register(a *app.App) {
	svc := &services{}
	setupElastic(a, svc)
	setupMinio(a, svc)
	setupRedis(a)
	setupAnalytics(a)
	setupAI(a)
	addCommands(a, svc)
}

func setupElastic(a *app.App, svc *services) {
	c, err := elastic.New(a.Cfg)
	if err != nil {
		fatal("ELASTIC: can't use ELASTICSEARCH_URL: %v", err)
		return
	}
	if c == nil {
		return
	}
	// As in the Java server, a failing index migration stops the start
	if a.Cfg.Get("pastefy.automigrate", "true") == "true" {
		if err := c.Migrate(); err != nil {
			fatal("ELASTIC: automigration failed: %v", err)
			return
		}
	}
	svc.elastic = c
	svc.index = &elastic.Index{C: c, Store: a.Store}
	a.ElasticEnabled = true
	a.CountIndexedPastes = c.Count
	a.Store.Search = svc.index
	pastes.SetSearcher(&elastic.Searcher{App: a, C: c})
	// Failed index and delete calls are retried every minute, so search doesn't keep an old copy
	a.EveryMinute(svc.index.RetryPending)
}

func setupMinio(a *app.App, svc *services) {
	o, err := minio.New(a.Cfg)
	if err != nil {
		fatal("MINIO: can't use MINIO_SERVER: %v", err)
		return
	}
	if o == nil {
		return
	}
	svc.objects = o
	a.Store.Objects = o
}

func setupRedis(a *app.App) {
	if c := redis.New(a.Cfg); c != nil {
		a.Store.Cache = c
	}
}

func setupAnalytics(a *app.App) {
	s := analytics.New(a.Cfg)
	if s != nil {
		a.Analytics = s
		a.AnalyticsEnabled = true
		a.OnStart(s.Start)
	}
	analytics.Routes(a, s)
}

func setupAI(a *app.App) {
	provider, err := ai.NewProvider(a.Cfg)
	if errors.Is(err, ai.ErrNotConfigured) {
		return
	}
	if err != nil {
		// The Java server stopped with the same message (for example a provider without its token)
		fatal("AI: %v", err)
		return
	}
	js := jobs.New(a.DB, jobs.SettingsFrom(a.Cfg))
	s := ai.NewService(a.Store, provider, js, ai.OptionsFrom(a))
	a.AI = s
	a.AIEnabled = true
	a.Store.AI = s
	// The job workers and the sweeper run only while the server runs
	a.OnStart(s.Start)
}
