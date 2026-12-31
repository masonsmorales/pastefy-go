package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimitConcurrencyDropsClientsThatLeaveWhileWaiting(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	var calls int32
	h := limitConcurrency(1, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))

	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() { h.ServeHTTP(first, httptest.NewRequest("GET", "/", nil)); close(firstDone) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request didn't start")
	}

	// The only slot is taken; a client that has already gone away is dropped without reaching the handler
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := httptest.NewRecorder()
	secondDone := make(chan struct{})
	go func() {
		h.ServeHTTP(second, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled request kept waiting for a slot")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("handler called %d times, want 1", n)
	}
	if second.Body.Len() != 0 || second.Code != http.StatusOK || second.Flushed {
		t.Errorf("dropped request got a response: %d %q", second.Code, second.Body.String())
	}

	close(release)
	<-firstDone
	if first.Code != http.StatusNoContent {
		t.Errorf("first request: %d", first.Code)
	}
	// The slot is free again
	third := httptest.NewRecorder()
	h.ServeHTTP(third, httptest.NewRequest("GET", "/", nil))
	<-entered
	if third.Code != http.StatusNoContent {
		t.Errorf("request after the slot was freed: %d", third.Code)
	}
}
