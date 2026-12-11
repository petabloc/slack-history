package security

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// DefaultMSRCURL is the Microsoft Security Response Center CVRF API root.
const DefaultMSRCURL = "https://api.msrc.microsoft.com/cvrf/v3.0"

// MSRCClient reads Microsoft's CVRF API. It is the earliest source for
// Windows / .NET / Azure: MSRC flags "Exploited:Yes" on release day, typically
// 12-35 hours before CISA KEV or third-party trackers.
type MSRCClient struct {
	URL string
	HC  *http.Client
}

type msrcUpdates struct {
	Value []struct {
		ID                 string `json:"ID"`
		InitialReleaseDate string `json:"InitialReleaseDate"`
		CurrentReleaseDate string `json:"CurrentReleaseDate"`
		CvrfURL            string `json:"CvrfUrl"`
	} `json:"value"`
}

type msrcDoc struct {
	ProductTree struct {
		FullProductName []struct {
			ProductID string `json:"ProductID"`
			Value     string `json:"Value"`
		} `json:"FullProductName"`
	} `json:"ProductTree"`
	Vulnerability []struct {
		Title struct {
			Value string `json:"Value"`
		} `json:"Title"`
		CVE     string `json:"CVE"`
		Threats []struct {
			Type        int `json:"Type"`
			Description struct {
				Value string `json:"Value"`
			} `json:"Description"`
			ProductID []string `json:"ProductID"`
		} `json:"Threats"`
		CVSSScoreSets []struct {
			BaseScore float64  `json:"BaseScore"`
			Vector    string   `json:"Vector"`
			ProductID []string `json:"ProductID"`
		} `json:"CVSSScoreSets"`
		RevisionHistory []struct {
			Date string `json:"Date"`
		} `json:"RevisionHistory"`
	} `json:"Vulnerability"`
}

var (
	msrcDocID   = regexp.MustCompile(`^(\d{4}-[A-Za-z]{3}|[A-Za-z]{3}-\d{4})$`)
	msrcWindows = regexp.MustCompile(`(?i)\bwindows (server|10|11|\d)|windows server|internet information|exchange server|sharepoint`)
	msrcDotNet  = regexp.MustCompile(`(?i)\.NET`)
	msrcAzure   = regexp.MustCompile(`(?i)azure`)
	msrcNotAz   = regexp.MustCompile(`(?i)azure linux`)
)

func (m *MSRCClient) base() string {
	if m.URL != "" {
		return strings.TrimRight(m.URL, "/")
	}
	return DefaultMSRCURL
}

func (m *MSRCClient) client() *http.Client {
	if m.HC != nil {
		return m.HC
	}
	return newHTTPClient()
}

// Fetch returns Windows/.NET/Azure CVEs first published at or after `since`
// that are exploited, publicly disclosed or rated Critical by Microsoft.
// Only documents updated since `since` (and published within ~70 days of now)
// are downloaded. If some documents fail, the candidates from the others are
// still returned together with a non-nil error, so callers can deliver what
// was found but know the window was not fully covered.
func (m *MSRCClient) Fetch(ctx context.Context, since, now time.Time) ([]*Candidate, error) {
	resp, err := get(ctx, m.client(), m.base()+"/updates", "application/json")
	if err != nil {
		return nil, fmt.Errorf("msrc: updates: %w", err)
	}
	var ups msrcUpdates
	err = json.NewDecoder(resp.Body).Decode(&ups)
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("msrc: updates decode: %w", err)
	}

	var out []*Candidate
	var firstErr error
	for _, u := range ups.Value {
		if !msrcDocID.MatchString(u.ID) {
			continue
		}
		initial, e1 := parseMSRCTime(u.InitialReleaseDate)
		current, e2 := parseMSRCTime(u.CurrentReleaseDate)
		if e1 != nil || e2 != nil || initial.Before(now.AddDate(0, 0, -70)) || current.Before(since) {
			continue
		}
		cs, err := m.fetchDoc(ctx, u.CvrfURL, since)
		if err != nil {
			log.Printf("msrc: document %s: %v", u.ID, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, cs...)
	}
	if firstErr != nil {
		return out, fmt.Errorf("msrc: %w", firstErr)
	}
	return out, nil
}

func (m *MSRCClient) fetchDoc(ctx context.Context, url string, since time.Time) ([]*Candidate, error) {
	resp, err := get(ctx, m.client(), url, "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var doc msrcDoc
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return parseMSRCDoc(&doc, since), nil
}

func parseMSRCTime(s string) (time.Time, error) {
	s = strings.TrimSuffix(s, "Z")
	if len(s) > 19 {
		s = s[:19]
	}
	return time.Parse("2006-01-02T15:04:05", s)
}

func parseMSRCDoc(doc *msrcDoc, since time.Time) []*Candidate {
	names := make(map[string]string, len(doc.ProductTree.FullProductName))
	for _, p := range doc.ProductTree.FullProductName {
		names[p.ProductID] = p.Value
	}

	var out []*Candidate
	for _, v := range doc.Vulnerability {
		if v.CVE == "" || len(v.RevisionHistory) == 0 {
			continue
		}
		var first time.Time
		for _, r := range v.RevisionHistory {
			if t, err := parseMSRCTime(r.Date); err == nil && (first.IsZero() || t.Before(first)) {
				first = t
			}
		}
		if first.IsZero() || first.Before(since) {
			continue
		}

		var exploitStatus, severity string
		prod := map[string]bool{}
		for _, th := range v.Threats {
			switch th.Type {
			case 1:
				exploitStatus += " " + th.Description.Value
			case 3:
				if severity == "" {
					severity = th.Description.Value
				}
			}
			for _, id := range th.ProductID {
				prod[names[id]] = true
			}
		}
		var base float64
		var vector string
		for _, cs := range v.CVSSScoreSets {
			if cs.BaseScore > base {
				base = cs.BaseScore
			}
			if vector == "" && cs.Vector != "" {
				vector = cs.Vector
			}
			for _, id := range cs.ProductID {
				prod[names[id]] = true
			}
		}

		exploited := strings.Contains(exploitStatus, "Exploited:Yes")
		disclosed := strings.Contains(exploitStatus, "Publicly Disclosed:Yes")
		critical := severity == "Critical"
		if !exploited && !disclosed && !critical {
			continue
		}

		var products strings.Builder
		for n := range prod {
			products.WriteString(n)
			products.WriteByte('\n')
		}
		ptxt := products.String()
		var plats []string
		if msrcWindows.MatchString(ptxt) {
			plats = append(plats, "Windows")
		}
		if msrcDotNet.MatchString(ptxt) || msrcDotNet.MatchString(v.Title.Value) {
			plats = append(plats, ".NET")
		}
		if az := msrcNotAz.ReplaceAllString(ptxt+v.Title.Value, ""); msrcAzure.MatchString(az) {
			plats = append(plats, "Azure")
		}
		if len(plats) == 0 {
			continue
		}

		id := normalizeCVE(v.CVE)
		c := &Candidate{
			CVE:       id,
			Title:     v.Title.Value,
			Platforms: plats,
			CVSS:      base,
			Vector:    ParseVector(vector),
		}
		if exploited {
			c.Signals = append(c.Signals, Signal{At: first, Kind: SignalExploited, Source: "MSRC", Detail: "Exploited:Yes"})
		}
		if disclosed {
			c.Signals = append(c.Signals, Signal{At: first, Kind: SignalDisclosed, Source: "MSRC", Detail: "Publicly Disclosed:Yes"})
		}
		if critical {
			c.Signals = append(c.Signals, Signal{At: first, Kind: SignalCritical, Source: "MSRC", Detail: fmt.Sprintf("Severity Critical, CVSS %.1f", base)})
		}
		c.AddLink("MSRC", "https://msrc.microsoft.com/update-guide/vulnerability/"+id)
		out = append(out, c)
	}
	return out
}
