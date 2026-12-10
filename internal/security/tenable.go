package security

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultTenableURL is the Tenable site root.
const DefaultTenableURL = "https://www.tenable.com"

// TenableClient reads Tenable's public CVE pages and search API.
//
// NOTE: these endpoints are public but undocumented and unsupported; the page
// data comes from the site's embedded Next.js JSON. Treat this client as
// best-effort enrichment: every caller must tolerate errors, and nothing
// depends on it for the MSRC/KEV core path.
type TenableClient struct {
	URL string
	HC  *http.Client
}

// TenableWatch is a Tenable Research "security watch" note on a CVE.
type TenableWatch struct {
	At   time.Time
	Text string
}

// TenableInfo is the subset of a Tenable CVE record we use.
type TenableInfo struct {
	ID          string
	Description string
	Severity    string // CVSS v3 severity, e.g. "Critical"
	CVSS3       float64
	Vector      string
	EPSS        float64
	Published   time.Time
	AppCPEs     []string // application CPEs only (OS CPEs mislabel the platform)
	Names       []string // marketing names, e.g. "NemesIIS"
	VoC         bool     // Tenable "Vulnerability of Concern"
	VoCText     string
	VoCAt       time.Time
	Watches     []TenableWatch
}

type tenableCVE struct {
	DocID        string   `json:"doc_id"`
	Description  string   `json:"description"`
	Published    string   `json:"publication_date"`
	CVSS3Score   *float64 `json:"cvss3_base_score"`
	CVSS3Sev     string   `json:"cvss3_severity"`
	CVSS3Vector  string   `json:"cvss3_vector_string"`
	EPSS         *float64 `json:"epss_score"`
	CPE          []string `json:"cpe"`
	Names        []string `json:"vulnerability_names"`
	SRTState     string   `json:"srt_state"`
	SRTDesc      string   `json:"srt_description"`
	SRTAt        string   `json:"srt_date_established"`
	SecurityWatc []struct {
		Description string `json:"description"`
		Established string `json:"established"`
	} `json:"security_watches"`
}

var nextData = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__"[^>]*>(.*?)</script>`)

func (t *TenableClient) base() string {
	if t.URL != "" {
		return strings.TrimRight(t.URL, "/")
	}
	return DefaultTenableURL
}

func (t *TenableClient) client() *http.Client {
	if t.HC != nil {
		return t.HC
	}
	return newHTTPClient()
}

// GetCVE fetches Tenable's record for one CVE.
func (t *TenableClient) GetCVE(ctx context.Context, id string) (*TenableInfo, error) {
	resp, err := get(ctx, t.client(), t.base()+"/cve/"+url.PathEscape(id), "text/html")
	if err != nil {
		return nil, fmt.Errorf("tenable: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("tenable: read: %w", err)
	}
	return parseTenablePage(body)
}

func parseTenablePage(body []byte) (*TenableInfo, error) {
	m := nextData.FindSubmatch(body)
	if m == nil {
		return nil, fmt.Errorf("tenable: page data not found (site format changed?)")
	}
	var nd struct {
		Props struct {
			PageProps struct {
				CVE *tenableCVE `json:"cve"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(m[1], &nd); err != nil {
		return nil, fmt.Errorf("tenable: decode: %w", err)
	}
	c := nd.Props.PageProps.CVE
	if c == nil || c.DocID == "" {
		return nil, fmt.Errorf("tenable: no record")
	}
	info := &TenableInfo{
		ID:          c.DocID,
		Description: c.Description,
		Severity:    c.CVSS3Sev,
		Vector:      c.CVSS3Vector,
		Names:       c.Names,
		Published:   parseTenableTime(c.Published),
	}
	if c.CVSS3Score != nil {
		info.CVSS3 = *c.CVSS3Score
	}
	if c.EPSS != nil {
		info.EPSS = *c.EPSS
	}
	for _, cpe := range c.CPE {
		if strings.HasPrefix(cpe, "cpe:2.3:a:") {
			parts := strings.Split(cpe, ":")
			if len(parts) > 5 {
				info.AppCPEs = append(info.AppCPEs, strings.ReplaceAll(parts[3]+" "+parts[4], "_", " "))
			}
		}
	}
	if c.SRTState == "vulnerability_of_concern" {
		info.VoC = true
		info.VoCText = c.SRTDesc
		info.VoCAt = parseTenableTime(c.SRTAt)
	}
	for _, w := range c.SecurityWatc {
		info.Watches = append(info.Watches, TenableWatch{At: parseTenableTime(w.Established), Text: w.Description})
	}
	return info, nil
}

func parseTenableTime(s string) time.Time {
	if len(s) >= 19 {
		if t, err := time.Parse("2006-01-02T15:04:05", s[:19]); err == nil {
			return t
		}
	}
	return time.Time{}
}

// WatchedCVEs returns CVEs that Tenable Research put on a security watch
// between from and to (up to 3 pages of 50).
func (t *TenableClient) WatchedCVEs(ctx context.Context, from, to time.Time) ([]string, error) {
	q := fmt.Sprintf("security_watches.established:([%s TO %s])", from.UTC().Format("2006-01-02"), to.UTC().Format("2006-01-02"))
	var ids []string
	for page := 1; page <= 3; page++ {
		u := fmt.Sprintf("%s/cve/api/v1/search?q=%s&page=%d", t.base(), url.QueryEscape(q), page)
		resp, err := get(ctx, t.client(), u, "application/json")
		if err != nil {
			return ids, fmt.Errorf("tenable: search: %w", err)
		}
		var r struct {
			Data struct {
				Total int `json:"total"`
				Hits  []struct {
					ID string `json:"_id"`
				} `json:"hits"`
			} `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if err != nil {
			return ids, fmt.Errorf("tenable: search decode: %w", err)
		}
		for _, h := range r.Data.Hits {
			ids = append(ids, normalizeCVE(h.ID))
		}
		if page*50 >= r.Data.Total {
			break
		}
	}
	return ids, nil
}

var (
	exploitedPhrase = regexp.MustCompile(`(?i)(actively|mass|corroborated|confirmed|observed|reported)[^.]{0,40}exploit|exploited in the wild|in the wild`)
	notExploited    = regexp.MustCompile(`(?i)monitoring for|no (known|evidence)`)
	pocPhrase       = regexp.MustCompile(`(?i)exploit|proof.of.concept|\bPoC`)
)

// ClassifyWatchText turns Tenable analyst text into a signal kind. "We are
// monitoring for exploitation" is NOT exploitation.
func ClassifyWatchText(txt string) (SignalKind, bool) {
	if exploitedPhrase.MatchString(txt) && !notExploited.MatchString(txt) {
		return SignalExploited, true
	}
	if pocPhrase.MatchString(txt) {
		return SignalPoC, true
	}
	return "", false
}

// Apply merges Tenable data into a candidate: platforms (from the description
// and application CPEs), CVSS vector, EPSS, signals and a link.
func (info *TenableInfo) Apply(c *Candidate) {
	text := info.Description + " " + strings.Join(info.AppCPEs, " ") + " " + strings.Join(info.Names, " ")
	c.AddPlatforms(MatchPlatforms(text)...)
	if c.Description == "" {
		c.Description = info.Description
	}
	if c.Title == "" {
		c.Title = firstSentence(info.Description, 100)
	}
	if c.Vector == nil {
		c.Vector = ParseVector(info.Vector)
	}
	if info.CVSS3 > c.CVSS {
		c.CVSS = info.CVSS3
	}
	if info.EPSS > c.EPSS {
		c.EPSS = info.EPSS
	}
	if info.VoC {
		kind, ok := ClassifyWatchText(info.VoCText)
		if !ok {
			kind = SignalPoC
		}
		c.Signals = append(c.Signals, Signal{At: info.VoCAt, Kind: kind, Source: "Tenable", Detail: "Vulnerability of Concern"})
	}
	for _, w := range info.Watches {
		if kind, ok := ClassifyWatchText(w.Text); ok && !w.At.IsZero() {
			c.Signals = append(c.Signals, Signal{At: w.At, Kind: kind, Source: "Tenable", Detail: truncate(w.Text, 120)})
		}
	}
	if info.Severity == "Critical" && !info.Published.IsZero() {
		c.Signals = append(c.Signals, Signal{At: info.Published, Kind: SignalCritical, Source: "Tenable", Detail: fmt.Sprintf("CVSS %.1f", info.CVSS3)})
	}
	c.AddLink("Tenable", "https://www.tenable.com/cve/"+c.CVE)
}

func firstSentence(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i > 0 && i < max {
		return s[:i+1]
	}
	return truncate(s, max)
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
