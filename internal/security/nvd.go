package security

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// DefaultNVDURL is the NVD CVE API 2.0 endpoint.
const DefaultNVDURL = "https://services.nvd.nist.gov/rest/json/cves/2.0"

// NVDClient is the fallback source for a CVE's CVSS vector/description when
// Tenable is unavailable. NVD is rate limited (5 requests per 30s without a
// key), so callers cap how many lookups they make per run.
type NVDClient struct {
	URL    string
	APIKey string
	HC     *http.Client
}

// Lookup fetches description, CVSS v3 score and vector for one CVE.
func (n *NVDClient) Lookup(ctx context.Context, id string) (desc string, score float64, vector string, err error) {
	base := n.URL
	if base == "" {
		base = DefaultNVDURL
	}
	hc := n.HC
	if hc == nil {
		hc = newHTTPClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?cveId="+url.QueryEscape(id), nil)
	if err != nil {
		return "", 0, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	if n.APIKey != "" {
		req.Header.Set("apiKey", n.APIKey)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", 0, "", fmt.Errorf("nvd: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, "", fmt.Errorf("nvd: status %d", resp.StatusCode)
	}
	var r struct {
		Vulnerabilities []struct {
			CVE struct {
				Descriptions []struct {
					Lang  string `json:"lang"`
					Value string `json:"value"`
				} `json:"descriptions"`
				Metrics struct {
					V31 []struct {
						CVSSData struct {
							BaseScore    float64 `json:"baseScore"`
							VectorString string  `json:"vectorString"`
						} `json:"cvssData"`
					} `json:"cvssMetricV31"`
					V30 []struct {
						CVSSData struct {
							BaseScore    float64 `json:"baseScore"`
							VectorString string  `json:"vectorString"`
						} `json:"cvssData"`
					} `json:"cvssMetricV30"`
				} `json:"metrics"`
			} `json:"cve"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", 0, "", fmt.Errorf("nvd: decode: %w", err)
	}
	if len(r.Vulnerabilities) == 0 {
		return "", 0, "", fmt.Errorf("nvd: %s not found", id)
	}
	c := r.Vulnerabilities[0].CVE
	for _, d := range c.Descriptions {
		if d.Lang == "en" {
			desc = d.Value
			break
		}
	}
	switch {
	case len(c.Metrics.V31) > 0:
		score, vector = c.Metrics.V31[0].CVSSData.BaseScore, c.Metrics.V31[0].CVSSData.VectorString
	case len(c.Metrics.V30) > 0:
		score, vector = c.Metrics.V30[0].CVSSData.BaseScore, c.Metrics.V30[0].CVSSData.VectorString
	}
	return desc, score, vector, nil
}
