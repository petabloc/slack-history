package security

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// DefaultKEVURL is CISA's Known Exploited Vulnerabilities JSON feed.
const DefaultKEVURL = "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json"

// KEVClient reads the CISA KEV catalog.
type KEVClient struct {
	URL string
	HC  *http.Client // optional; defaults to a client with a 90s timeout
}

type kevCatalog struct {
	Vulnerabilities []struct {
		CVEID             string `json:"cveID"`
		VendorProject     string `json:"vendorProject"`
		Product           string `json:"product"`
		VulnerabilityName string `json:"vulnerabilityName"`
		DateAdded         string `json:"dateAdded"`
		ShortDescription  string `json:"shortDescription"`
		DueDate           string `json:"dueDate"`
		Ransomware        string `json:"knownRansomwareCampaignUse"`
	} `json:"vulnerabilities"`
}

// Fetch returns catalog entries added on or after `since` (day granularity).
// Platforms are matched from vendor/product/name only; pipeline enrichment
// refines them (e.g. from CPE data) before the rules run.
func (k *KEVClient) Fetch(ctx context.Context, since time.Time) ([]*Candidate, error) {
	url := k.URL
	if url == "" {
		url = DefaultKEVURL
	}
	resp, err := get(ctx, k.client(), url, "application/json")
	if err != nil {
		return nil, fmt.Errorf("kev: %w", err)
	}
	defer resp.Body.Close()
	var cat kevCatalog
	if err := json.NewDecoder(resp.Body).Decode(&cat); err != nil {
		return nil, fmt.Errorf("kev: decode: %w", err)
	}
	day := since.UTC().Truncate(24 * time.Hour)
	var out []*Candidate
	for _, v := range cat.Vulnerabilities {
		added, err := time.Parse("2006-01-02", v.DateAdded)
		if err != nil || added.Before(day) {
			continue
		}
		id := normalizeCVE(v.CVEID)
		c := &Candidate{
			CVE:         id,
			Title:       v.VulnerabilityName,
			Description: v.ShortDescription,
			KEVDue:      v.DueDate,
			Platforms:   MatchPlatforms(v.VendorProject + " " + v.Product + " " + v.VulnerabilityName),
		}
		detail := ""
		if v.DueDate != "" {
			detail = "CISA due " + v.DueDate
		}
		c.Signals = append(c.Signals, Signal{At: added, Kind: SignalExploited, Source: "CISA KEV", Detail: detail})
		c.AddLink("CISA KEV", "https://www.cisa.gov/known-exploited-vulnerabilities-catalog?search_api_fulltext="+id)
		c.AddLink("NVD", "https://nvd.nist.gov/vuln/detail/"+id)
		out = append(out, c)
	}
	return out, nil
}

func (k *KEVClient) client() *http.Client {
	if k.HC != nil {
		return k.HC
	}
	return newHTTPClient()
}
