package app

import (
	"net/http"
	"runtime"
)

// MaxConcurrentRequests is how many requests the server handles at once, from HTTP_SERVER_MIN_THREADS (default 8),
// HTTP_SERVER_MIN_MAXTHREADS and HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER (default 4), with the Java server's
// formula: max(min threads, max threads), where max threads defaults to CPU count x multiplier (16 on 4 CPUs).
// The Java server used it as its worker thread count; Go has no worker pool, so it limits requests in progress.
func (a *App) MaxConcurrentRequests() int {
	minThreads := a.Cfg.Int("http.server.min.threads", 8)
	maxThreads := a.Cfg.Int("http.server.min.maxthreads", runtime.NumCPU()*a.Cfg.Int("http.server.min.maxthreadscpumultiplier", 4))
	return max(minThreads, maxThreads)
}

// limitConcurrency lets at most n requests run at once. Others wait for a free slot, as requests waited for a free
// worker thread in the Java server; a client that disconnects while waiting is dropped.
func limitConcurrency(n int, next http.Handler) http.Handler {
	slots := make(chan struct{}, n)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		defer func() { <-slots }()
		next.ServeHTTP(w, r)
	})
}
