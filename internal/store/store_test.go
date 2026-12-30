package store

import (
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRandomString(t *testing.T) {
	for _, n := range []int{0, 1, 8, 60, 500} {
		s := RandomString(n)
		if len(s) != n {
			t.Errorf("RandomString(%d) has length %d", n, len(s))
		}
		for _, r := range s {
			if !strings.ContainsRune(alphaNumeric, r) {
				t.Errorf("RandomString(%d) contains %q", n, r)
			}
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		s := RandomString(8)
		if seen[s] {
			t.Fatalf("RandomString(8) repeated %s within 1000 calls", s)
		}
		seen[s] = true
	}
	// Every character of the alphabet shows up in a long string (catches a biased or truncated alphabet)
	long := RandomString(20000)
	for _, r := range alphaNumeric {
		if !strings.ContainsRune(long, r) {
			t.Errorf("%q never produced", r)
		}
	}
}

func TestSHA256Hex(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	}
	for _, tt := range tests {
		if got := SHA256Hex([]byte(tt.in)); got != tt.want {
			t.Errorf("SHA256Hex(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestNewStoreDefaults(t *testing.T) {
	s := New(&DB{Driver: "sqlite"})
	if s.MinioThreshold != -1 || s.Cache != nil || s.Objects != nil || s.Search != nil || s.AI != nil || cap(s.async) != 10000 {
		t.Errorf("New = %+v", s)
	}
}

func TestAsync(t *testing.T) {
	s := New(&DB{Driver: "sqlite"})
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		s.Async(func() { defer wg.Done(); n.Add(1) })
	}
	wg.Wait()
	if n.Load() != 200 {
		t.Errorf("%d of 200 tasks ran", n.Load())
	}
}

func TestAsyncRecoversFromPanics(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := &Store{async: make(chan func(), 10)}
	go s.worker() // a single worker: it must survive the panic to run the next task
	done := make(chan struct{})
	s.Async(func() { panic("boom") })
	s.Async(func() { close(done) })
	<-done
}

func TestAsyncRunsWhenQueueIsFull(t *testing.T) {
	s := &Store{async: make(chan func())} // no buffer and no workers: every send falls through
	done := make(chan struct{})
	s.Async(func() { close(done) })
	<-done
}
