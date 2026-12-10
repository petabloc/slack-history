package security

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DefaultEPSSURL is the FIRST EPSS API.
const DefaultEPSSURL = "https://api.first.org/data/v1/epss"

// EPSSClient fetches current EPSS exploit-probability scores.
type EPSSClient struct {
	URL string
	HC  *http.Client
}

// Scores returns CVE -> EPSS probability (0..1) for the given ids.
func (e *EPSSClient) Scores(ctx context.Context, ids []string) (map[string]float64, error) {
	base := e.URL
	if base == "" {
		base = DefaultEPSSURL
	}
	hc := e.HC
	if hc == nil {
		hc = newHTTPClient()
	}
	out := map[string]float64{}
	for i := 0; i < len(ids); i += 50 {
		end := i + 50
		if end > len(ids) {
			end = len(ids)
		}
		resp, err := get(ctx, hc, base+"?cve="+url.QueryEscape(strings.Join(ids[i:end], ",")), "application/json")
		if err != nil {
			return out, fmt.Errorf("epss: %w", err)
		}
		var r struct {
			Data []struct {
				CVE  string `json:"cve"`
				EPSS string `json:"epss"`
			} `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if err != nil {
			return out, fmt.Errorf("epss: decode: %w", err)
		}
		for _, d := range r.Data {
			if f, err := strconv.ParseFloat(d.EPSS, 64); err == nil {
				out[normalizeCVE(d.CVE)] = f
			}
		}
	}
	return out, nil
}
