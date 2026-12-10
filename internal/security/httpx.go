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

// get performs a GET and returns the response (caller closes Body) after
// checking for a 200 status.
func get(ctx context.Context, hc *http.Client, url string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: status %d: %s", url, resp.StatusCode, string(b))
	}
	return resp, nil
}
