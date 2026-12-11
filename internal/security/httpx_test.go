package security

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func init() { retryDelays = []time.Duration{time.Millisecond, time.Millisecond} } // keep failure tests fast

func fastRetries(t *testing.T) {
	old := retryDelays
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { retryDelays = old })
}

func TestGetRetriesTransientFailures(t *testing.T) {
	fastRetries(t)
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) < 3 {
			http.Error(w, "upstream connect error", 503)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	resp, err := get(context.Background(), newHTTPClient(), srv.URL, "")
	if err != nil {
		t.Fatalf("two 503s then 200 should succeed: %v", err)
	}
	resp.Body.Close()
	if n != 3 {
		t.Errorf("attempts = %d, want 3", n)
	}
}

func TestGetGivesUpAndDoesNotRetryClientErrors(t *testing.T) {
	fastRetries(t)
	var n int32
	status := 503
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		http.Error(w, "nope", status)
	}))
	defer srv.Close()
	if _, err := get(context.Background(), newHTTPClient(), srv.URL, ""); err == nil || !strings.Contains(err.Error(), "503") || n != 3 {
		t.Errorf("persistent 503: err=%v attempts=%d (want 3)", err, n)
	}
	n, status = 0, 404
	if _, err := get(context.Background(), newHTTPClient(), srv.URL, ""); err == nil || n != 1 {
		t.Errorf("404 must not be retried: err=%v attempts=%d", err, n)
	}
}

func TestGetStopsRetryingWhenContextCancelled(t *testing.T) {
	old := retryDelays
	retryDelays = []time.Duration{time.Hour}
	defer func() { retryDelays = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := get(ctx, newHTTPClient(), srv.URL, ""); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("should return promptly on cancel: err=%v after %v", err, time.Since(start))
	}
}

func TestMSRCPartialFailureReturnsCandidatesAndError(t *testing.T) {
	fastRetries(t)
	srv := fixtureServer(t, fixtureOpts{})
	// Add a second in-window document that always fails next to the good one.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "503", 503) }))
	defer bad.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/msrc/updates", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"value":[
		 {"ID":"2026-Dec","InitialReleaseDate":"2026-12-08T08:00:00Z","CurrentReleaseDate":"2026-12-10T01:00:00Z","CvrfUrl":"` + srv.URL + `/msrc/doc"},
		 {"ID":"2026-Nov","InitialReleaseDate":"2026-11-10T08:00:00Z","CurrentReleaseDate":"2026-12-09T01:00:00Z","CvrfUrl":"` + bad.URL + `"}]}`))
	})
	front := httptest.NewServer(mux)
	defer front.Close()
	got, err := (&MSRCClient{URL: front.URL + "/msrc"}).Fetch(context.Background(), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), testNow)
	if err == nil {
		t.Error("a failed document must be reported so the cursor does not advance past it")
	}
	if len(got) == 0 {
		t.Error("candidates from the documents that did load must still be returned")
	}
}
