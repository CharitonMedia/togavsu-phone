package acceptance

import (
	"fmt"
	"net/http"
	"sync"
)

// faultTransport forwards all successful traffic to the real composed core.
// It can inject transport errors only, never responses or core capabilities.
type faultTransport struct {
	mu                sync.Mutex
	paths             map[string]bool
	requests          map[string]int
	failCalendarPatch string
	gatePath          string
	entered           chan struct{}
	release           chan struct{}
	afterPath         string
	after             func()
}

func newFaultTransport() *faultTransport {
	return &faultTransport{paths: map[string]bool{}, requests: map[string]int{}}
}
func (f *faultTransport) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[method+" "+path]
}
func (f *faultTransport) set(path string, fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths[path] = fail
}

// afterRead changes real core state after a successful read, to exercise walls
// changing between a party listing and its matter GET. It fabricates no response.
func (f *faultTransport) afterRead(path string, after func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterPath, f.after = path, after
}
func (f *faultTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" && r.URL.Hostname() != "::1" {
		return nil, fmt.Errorf("test refused nonlocal host")
	}
	f.mu.Lock()
	f.requests[r.Method+" "+r.URL.Path]++
	fail := f.paths[r.URL.Path] || (r.Method == http.MethodPatch && f.failCalendarPatch != "" && r.URL.Path == "/api/v1/calendar-events/"+f.failCalendarPatch)
	gatePath, entered, release := f.gatePath, f.entered, f.release
	f.mu.Unlock()
	if r.URL.Path == gatePath && entered != nil {
		entered <- struct{}{}
		<-release
		return nil, fmt.Errorf("synthetic blocked transport failure")
	}
	if fail {
		return nil, fmt.Errorf("synthetic transient transport failure")
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusOK {
		f.mu.Lock()
		var after func()
		if r.URL.Path == f.afterPath {
			after, f.after = f.after, nil
		}
		f.mu.Unlock()
		if after != nil {
			after()
		}
	}
	return resp, err
}
