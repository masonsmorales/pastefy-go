// Package jobs runs background jobs stored in pastefy_background_jobs (a port of the Java BackgroundJobService).
// Jobs are leased with a random token so several server instances can share one database: a job whose lease ran
// out is taken over by the next poll, and failed jobs are retried with a growing delay.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Handler runs one job. An error (or a panic) counts as a failed attempt.
type Handler func(job *store.BackgroundJob) error

// Settings are the AI_JOB_* values.
type Settings struct {
	Workers      int           // AI_JOB_WORKERS (default 2, at least 1)
	PollInterval time.Duration // AI_JOB_POLL_INTERVAL_MILLIS (default 5 s, at least 1 s)
	Lease        time.Duration // AI_JOB_LEASE_SECONDS (default 120 s, at least 30 s)
	MaxAttempts  int           // AI_JOB_MAX_ATTEMPTS (default 3, at least 1)
	RetryDelay   time.Duration // AI_JOB_RETRY_DELAY_SECONDS (default 60 s, at least 1 s), doubled per attempt
}

// SettingsFrom reads the AI_JOB_* settings with the Java server's defaults and lower limits.
func SettingsFrom(cfg *config.Config) Settings {
	return Settings{
		Workers:      max(1, cfg.Int("ai.jobs.workers", 2)),
		PollInterval: time.Duration(max(1000, cfg.Int("ai.jobs.pollintervalmillis", 5000))) * time.Millisecond,
		Lease:        time.Duration(max(30, cfg.Int("ai.jobs.leaseseconds", 120))) * time.Second,
		MaxAttempts:  max(1, cfg.Int("ai.jobs.maxattempts", 3)),
		RetryDelay:   time.Duration(max(1, cfg.Int("ai.jobs.retrydelayseconds", 60))) * time.Second,
	}
}

// Service polls for due jobs and runs them on a fixed number of workers.
type Service struct {
	db       *store.DB
	settings Settings
	handlers map[string]Handler
	active   atomic.Int32
	started  atomic.Bool
	enqueue  sync.Mutex
	// Now returns the current time (replaceable in tests).
	Now func() time.Time
}

// New creates the service; it does nothing until Start.
func New(db *store.DB, settings Settings) *Service {
	return &Service{db: db, settings: settings, handlers: map[string]Handler{}, Now: store.Now}
}

// Register sets the handler of a job type.
func (s *Service) Register(jobType string, h Handler) { s.handlers[jobType] = h }

// Start polls for jobs until ctx ends. Calling it again does nothing.
func (s *Service) Start(ctx context.Context) {
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	go Every(ctx, 0, s.settings.PollInterval, s.PollOnce)
}

// Every runs f after initial and then again each interval after the previous run ended (a fixed delay), until ctx
// ends. A panic in f is logged and doesn't stop the loop.
func Every(ctx context.Context, initial, interval time.Duration, f func()) {
	timer := time.NewTimer(initial)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("WARNING: background task failed: %v", r)
				}
			}()
			f()
		}()
		timer.Reset(interval)
	}
}

// Key is a job's deterministic key: type, entity, source version and prompt version.
func Key(jobType string, entityID, sourceVersion, promptVersion int) string {
	return fmt.Sprintf("%s:%d:%d:%d", jobType, entityID, sourceVersion, promptVersion)
}

func (s *Service) get(where string, args ...any) *store.BackgroundJob {
	var j store.BackgroundJob
	if err := s.db.Get(&j, "SELECT * FROM `pastefy_background_jobs` WHERE "+where+" LIMIT 1", args...); err != nil {
		if !store.IsNotFound(err) {
			log.Printf("WARNING: reading background jobs failed: %v", err)
		}
		return nil
	}
	return &j
}

// Enqueue adds a job. An existing job with the same key is left alone, except that a finished (DONE) one is set
// back to PENDING so it runs again.
func (s *Service) Enqueue(jobType string, entityID, sourceVersion, promptVersion int) error {
	s.enqueue.Lock()
	defer s.enqueue.Unlock()
	key := Key(jobType, entityID, sourceVersion, promptVersion)
	now := s.Now()
	if existing := s.get("`key` = ?", key); existing != nil {
		if store.Deref(existing.Status) == store.JobDone {
			_, err := s.db.Exec("UPDATE `pastefy_background_jobs` SET `status` = ?, `attempts` = 0, `available_at` = ?, "+
				"`lease_until` = NULL, `lease_token` = NULL, `last_error` = NULL WHERE `key` = ?", store.JobPending, now, key)
			return err
		}
		return nil
	}
	job := &store.BackgroundJob{
		Key: key, Type: store.Ptr(jobType), EntityID: store.Ptr(entityID), SourceVersion: store.Ptr(sourceVersion),
		PromptVersion: store.Ptr(promptVersion), Status: store.Ptr(store.JobPending), Attempts: store.Ptr(0),
		AvailableAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.Insert("background_jobs", job); err != nil {
		// Another instance may have inserted the same key at the same moment
		if s.get("`key` = ?", key) == nil {
			return err
		}
	}
	return nil
}

// PollOnce claims due jobs for the idle workers and starts them.
func (s *Service) PollOnce() {
	free := s.settings.Workers - int(s.active.Load())
	for i := 0; i < free; i++ {
		job := s.claimNext()
		if job == nil {
			return
		}
		s.active.Add(1)
		go s.execute(job)
	}
}

// claimNext leases the next pending job that is due, or a running job whose lease ran out.
func (s *Service) claimNext() *store.BackgroundJob {
	now := s.Now()
	job := s.get("`status` = ? AND `available_at` <= ?", store.JobPending, now)
	if job == nil {
		job = s.get("`status` = ? AND `lease_until` IS NOT NULL AND `lease_until` <= ?", store.JobRunning, now)
	}
	if job == nil {
		return nil
	}
	token := uuid.NewString()
	leaseUntil := s.Now().Add(s.settings.Lease)
	cond := "`available_at` <= ?"
	if store.Deref(job.Status) != store.JobPending {
		cond = "`lease_until` <= ?"
	}
	if _, err := s.db.Exec("UPDATE `pastefy_background_jobs` SET `status` = ?, `lease_until` = ?, `lease_token` = ? "+
		"WHERE `key` = ? AND `status` = ? AND "+cond, store.JobRunning, leaseUntil, token, job.Key, store.Deref(job.Status), now); err != nil {
		log.Printf("WARNING: Unable to poll background jobs: %v", err)
		return nil
	}
	// Only the instance whose token was written got the job
	return s.get("`key` = ? AND `lease_token` = ?", job.Key, token)
}

func (s *Service) execute(job *store.BackgroundJob) {
	defer s.active.Add(-1)
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%v", r)
			}
		}()
		h := s.handlers[store.Deref(job.Type)]
		if h == nil {
			return errors.New("No handler registered for job type " + store.Deref(job.Type))
		}
		return h(job)
	}()
	if err != nil {
		s.fail(job, err)
		return
	}
	s.updateLeased(job, "`status` = ?, `lease_until` = NULL, `lease_token` = NULL, `last_error` = NULL", store.JobDone)
}

// fail records a failed attempt: the job is retried after RetryDelay * 2^(attempts-1) (the exponent is capped at
// 10) until MaxAttempts is reached, then it is marked FAILED.
func (s *Service) fail(job *store.BackgroundJob, cause error) {
	attempts := store.Deref(job.Attempts) + 1
	msg := cause.Error()
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	if attempts >= s.settings.MaxAttempts {
		s.updateLeased(job, "`attempts` = ?, `lease_until` = NULL, `lease_token` = NULL, `last_error` = ?, `status` = ?",
			attempts, msg, store.JobFailed)
	} else {
		delay := s.settings.RetryDelay * time.Duration(int64(1)<<min(attempts-1, 10))
		s.updateLeased(job, "`attempts` = ?, `lease_until` = NULL, `lease_token` = NULL, `last_error` = ?, `status` = ?, `available_at` = ?",
			attempts, msg, store.JobPending, s.Now().Add(delay))
	}
	log.Printf("WARNING: Background job failed: %s: %v", job.Key, cause)
}

// updateLeased changes a job only while this worker still holds its lease.
func (s *Service) updateLeased(job *store.BackgroundJob, set string, args ...any) {
	args = append(args, job.Key, store.Deref(job.LeaseToken))
	if _, err := s.db.Exec("UPDATE `pastefy_background_jobs` SET "+set+" WHERE `key` = ? AND `lease_token` = ?", args...); err != nil {
		log.Printf("WARNING: updating background job %s failed: %v", job.Key, err)
	}
}

// Active returns how many jobs are running.
func (s *Service) Active() int { return int(s.active.Load()) }
