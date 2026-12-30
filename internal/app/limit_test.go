package app

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
)

func TestMaxConcurrentRequests(t *testing.T) {
	a := &App{Cfg: config.New()}
	if got, want := a.MaxConcurrentRequests(), max(8, runtime.NumCPU()*4); got != want {
		t.Errorf("default: got %d, want %d", got, want)
	}
	a.Cfg.Set("http.server.min.maxthreadscpumultiplier", "1")
	if got, want := a.MaxConcurrentRequests(), max(8, runtime.NumCPU()); got != want {
		t.Errorf("multiplier 1: got %d, want %d", got, want)
	}
	a.Cfg.Set("http.server.min.maxthreads", "100")
	if got := a.MaxConcurrentRequests(); got != 100 {
		t.Errorf("max threads 100: got %d", got)
	}
	a.Cfg.Set("http.server.min.threads", "200")
	if got := a.MaxConcurrentRequests(); got != 200 {
		t.Errorf("min threads 200: got %d", got)
	}
	// A value the validator refused is unset, so the computed default applies (CONFIG ERROR is logged there)
	c := config.New()
	c.Set("http.server.min.maxthreads", "lots")
	config.Validate(c, nil)
	if got, want := (&App{Cfg: c}).MaxConcurrentRequests(), max(8, runtime.NumCPU()*4); got != want {
		t.Errorf("bad value: got %d, want %d", got, want)
	}
}

func TestLimitConcurrency(t *testing.T) {
	var running, peak int32
	release := make(chan struct{})
	h := limitConcurrency(2, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&running, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		<-release
		atomic.AddInt32(&running, -1)
	}))
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		}()
	}
	time.Sleep(100 * time.Millisecond)
	if p := atomic.LoadInt32(&peak); p != 2 {
		t.Errorf("peak %d requests at once, want 2", p)
	}
	close(release)
	wg.Wait()
}
