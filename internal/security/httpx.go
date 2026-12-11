package security

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

const userAgent = "Mozilla/5.0 (compatible; security-watch-bot)"

// newHTTPClient returns a client with a sane timeout for feed fetching.
func newHTTPClient() *http.Client { return &http.Client{Timeout: 90 * time.Second} }

// retryDelays are the pauses before each retry of a transient failure
// (network error, 429 or 5xx). A variable so tests can shorten them.
var retryDelays = []time.Duration{2 * time.Second, 6 * time.Second}

// get performs a GET, retrying transient failures, and returns the response
// (caller closes Body) after checking for a 200 status.
func get(ctx context.Context, hc *http.Client, url string, accept string) (*http.Response, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		resp, retryable, err := getOnce(ctx, hc, url, accept)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !retryable || attempt >= len(retryDelays) || ctx.Err() != nil {
			return nil, lastErr
		}
		select {
		case <-time.After(retryDelays[attempt]):
		case <-ctx.Done():
			return nil, lastErr
		}
	}
}

func getOnce(ctx context.Context, hc *http.Client, url string, accept string) (*http.Response, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retryable, fmt.Errorf("GET %s: status %d: %s", url, resp.StatusCode, string(b))
	}
	return resp, false, nil
}
