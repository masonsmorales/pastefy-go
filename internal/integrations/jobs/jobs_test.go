package jobs

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

func newService(t *testing.T, s Settings) (*Service, *store.DB) {
	a := testapp.New(t, nil)
	return New(a.DB, s), a.DB
}

func job(t *testing.T, db *store.DB, key string) *store.BackgroundJob {
	var j store.BackgroundJob
	if err := db.Get(&j, "SELECT * FROM `pastefy_background_jobs` WHERE `key` = ?", key); err != nil {
		t.Fatal(err)
	}
	return &j
}

func waitIdle(t *testing.T, s *Service) {
	deadline := time.Now().Add(5 * time.Second)
	for s.Active() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
}

func TestSettingsLimits(t *testing.T) {
	a := testapp.New(t, map[string]string{"ai.jobs.workers": "0", "ai.jobs.pollintervalmillis": "10", "ai.jobs.leaseseconds": "1",
		"ai.jobs.maxattempts": "0", "ai.jobs.retrydelayseconds": "0"})
	s := SettingsFrom(a.Cfg)
	if s.Workers != 1 || s.PollInterval != time.Second || s.Lease != 30*time.Second || s.MaxAttempts != 1 || s.RetryDelay != time.Second {
		t.Errorf("got %+v", s)
	}
	d := SettingsFrom(testapp.New(t, nil).Cfg)
	if d.Workers != 2 || d.PollInterval != 5*time.Second || d.Lease != 120*time.Second || d.MaxAttempts != 3 || d.RetryDelay != 60*time.Second {
		t.Errorf("defaults %+v", d)
	}
}

func TestEnqueueRunAndRequeue(t *testing.T) {
	s, db := newService(t, Settings{Workers: 2, Lease: time.Minute, MaxAttempts: 3, RetryDelay: time.Minute})
	var ran atomic.Int32
	s.Register(store.JobTypePasteAIInfo, func(j *store.BackgroundJob) error {
		if store.Deref(j.EntityID) != 7 || store.Deref(j.Status) != store.JobRunning || j.LeaseToken == nil {
			t.Errorf("unexpected job %+v", j)
		}
		ran.Add(1)
		return nil
	})
	if err := s.Enqueue(store.JobTypePasteAIInfo, 7, 3, 1); err != nil {
		t.Fatal(err)
	}
	key := "PASTE_AI_INFO:7:3:1"
	j := job(t, db, key)
	if store.Deref(j.Status) != store.JobPending || store.Deref(j.Attempts) != 0 || j.AvailableAt == nil {
		t.Fatalf("new job %+v", j)
	}
	// Enqueuing a pending job again changes nothing
	s.Enqueue(store.JobTypePasteAIInfo, 7, 3, 1)
	if n := db.Count("SELECT COUNT(*) FROM `pastefy_background_jobs`"); n != 1 {
		t.Fatalf("%d jobs", n)
	}
	s.PollOnce()
	waitIdle(t, s)
	j = job(t, db, key)
	if ran.Load() != 1 || store.Deref(j.Status) != store.JobDone || j.LeaseToken != nil || j.LeaseUntil != nil {
		t.Fatalf("after run: ran=%d %+v", ran.Load(), j)
	}
	// A finished job queued again runs again
	s.Enqueue(store.JobTypePasteAIInfo, 7, 3, 1)
	if j = job(t, db, key); store.Deref(j.Status) != store.JobPending {
		t.Fatalf("not requeued: %+v", j)
	}
	s.PollOnce()
	waitIdle(t, s)
	if ran.Load() != 2 {
		t.Errorf("ran %d times", ran.Load())
	}
}

func TestRetriesWithBackoffThenFails(t *testing.T) {
	s, db := newService(t, Settings{Workers: 1, Lease: time.Minute, MaxAttempts: 3, RetryDelay: 10 * time.Second})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.Register(store.JobTypePasteAIInfo, func(j *store.BackgroundJob) error { return errors.New("model unavailable") })
	s.Enqueue(store.JobTypePasteAIInfo, 1, 1, 1)
	key := "PASTE_AI_INFO:1:1:1"

	s.PollOnce()
	waitIdle(t, s)
	j := job(t, db, key)
	if store.Deref(j.Status) != store.JobPending || store.Deref(j.Attempts) != 1 || store.Deref(j.LastError) != "model unavailable" ||
		!j.AvailableAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("after 1st failure: %+v (available %v)", j, j.AvailableAt)
	}
	// Not due yet
	s.PollOnce()
	waitIdle(t, s)
	if store.Deref(job(t, db, key).Attempts) != 1 {
		t.Fatal("ran before it was due")
	}
	now = now.Add(10 * time.Second)
	s.PollOnce()
	waitIdle(t, s)
	j = job(t, db, key)
	if store.Deref(j.Attempts) != 2 || !j.AvailableAt.Equal(now.Add(20*time.Second)) {
		t.Fatalf("after 2nd failure: %+v (available %v)", j, j.AvailableAt)
	}
	now = now.Add(20 * time.Second)
	s.PollOnce()
	waitIdle(t, s)
	j = job(t, db, key)
	if store.Deref(j.Status) != store.JobFailed || store.Deref(j.Attempts) != 3 {
		t.Fatalf("after 3rd failure: %+v", j)
	}
	// A failed job is not queued again
	s.Enqueue(store.JobTypePasteAIInfo, 1, 1, 1)
	if store.Deref(job(t, db, key).Status) != store.JobFailed {
		t.Error("failed job was requeued")
	}
}

func TestExpiredLeaseIsTakenOver(t *testing.T) {
	s, db := newService(t, Settings{Workers: 1, Lease: time.Minute, MaxAttempts: 3, RetryDelay: time.Second})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	var ran atomic.Int32
	s.Register(store.JobTypePasteAIInfo, func(j *store.BackgroundJob) error { ran.Add(1); return nil })
	s.Enqueue(store.JobTypePasteAIInfo, 1, 1, 1)
	// Another instance leased the job and died
	db.Exec("UPDATE `pastefy_background_jobs` SET `status` = ?, `lease_token` = 'other', `lease_until` = ?", store.JobRunning, now.Add(time.Minute))
	s.PollOnce()
	waitIdle(t, s)
	if ran.Load() != 0 {
		t.Fatal("took over a live lease")
	}
	now = now.Add(2 * time.Minute)
	s.PollOnce()
	waitIdle(t, s)
	if ran.Load() != 1 || store.Deref(job(t, db, "PASTE_AI_INFO:1:1:1").Status) != store.JobDone {
		t.Error("expired lease not taken over")
	}
}

func TestPanicsAndMissingHandlersFail(t *testing.T) {
	s, db := newService(t, Settings{Workers: 2, Lease: time.Minute, MaxAttempts: 1, RetryDelay: time.Second})
	s.Register(store.JobTypePasteAIInfo, func(j *store.BackgroundJob) error { panic("boom") })
	s.Enqueue(store.JobTypePasteAIInfo, 1, 1, 1)
	s.Enqueue("OTHER", 2, 1, 1)
	s.PollOnce()
	waitIdle(t, s)
	if j := job(t, db, "PASTE_AI_INFO:1:1:1"); store.Deref(j.Status) != store.JobFailed || store.Deref(j.LastError) != "boom" {
		t.Errorf("panic: %+v", j)
	}
	if j := job(t, db, "OTHER:2:1:1"); store.Deref(j.Status) != store.JobFailed || store.Deref(j.LastError) != "No handler registered for job type OTHER" {
		t.Errorf("no handler: %+v", j)
	}
}

func TestWorkerLimit(t *testing.T) {
	s, _ := newService(t, Settings{Workers: 2, Lease: time.Minute, MaxAttempts: 1, RetryDelay: time.Second})
	release := make(chan struct{})
	var running atomic.Int32
	s.Register(store.JobTypePasteAIInfo, func(j *store.BackgroundJob) error { running.Add(1); <-release; return nil })
	for i := 1; i <= 4; i++ {
		s.Enqueue(store.JobTypePasteAIInfo, i, 1, 1)
	}
	s.PollOnce()
	time.Sleep(50 * time.Millisecond)
	s.PollOnce()
	time.Sleep(50 * time.Millisecond)
	if running.Load() != 2 {
		t.Errorf("%d running, want 2", running.Load())
	}
	close(release)
	waitIdle(t, s)
}
