package security

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKEVFetchParsesAndFiltersByDate(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	k := &KEVClient{URL: srv.URL + "/kev.json"}
	got, err := k.Fetch(context.Background(), time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]*Candidate{}
	for _, c := range got {
		ids[c.CVE] = c
	}
	for _, want := range []string{"CVE-2026-142748", "CVE-2026-52910", "CVE-2026-0342", "CVE-2026-23871"} {
		if ids[want] == nil {
			t.Errorf("missing %s", want)
		}
	}
	for _, old := range []string{"CVE-2026-131914", "CVE-2025-55182", "CVE-2026-139934"} {
		if ids[old] != nil {
			t.Errorf("%s was added before the window and must be skipped", old)
		}
	}
	c := ids["CVE-2026-142748"]
	if c.KEVDue != "2026-12-12" || len(c.Signals) != 1 || c.Signals[0].Kind != SignalExploited || c.Signals[0].Source != "CISA KEV" {
		t.Errorf("bad KEV candidate: %+v", c)
	}
	if strings.Join(ids["CVE-2026-52910"].Platforms, ",") != "Linux" {
		t.Errorf("kernel platform = %v", ids["CVE-2026-52910"].Platforms)
	}
	if len(ids["CVE-2026-0342"].Platforms) != 0 {
		t.Errorf("PAN-OS is a network device and must not match a platform: %v", ids["CVE-2026-0342"].Platforms)
	}
}

func TestMSRCFetchParsesFixtureAndSkipsOutOfWindowDocs(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	m := &MSRCClient{URL: srv.URL + "/msrc"}
	got, err := m.Fetch(context.Background(), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), testNow)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*Candidate{}
	for _, c := range got {
		by[c.CVE] = c
	}
	// Three exploited Microsoft CVEs; the noise entries (not exploited, not critical) are skipped.
	for _, id := range []string{"CVE-2026-142748", "CVE-2026-145693", "CVE-2026-139934"} {
		if by[id] == nil {
			t.Fatalf("missing %s; got %d candidates", id, len(got))
		}
	}
	if len(by) != 3 {
		t.Errorf("expected only the 3 exploited CVEs, got %d", len(by))
	}
	c := by["CVE-2026-142748"]
	if !c.Vector.PublicFacing() || c.CVSS != 9.8 {
		t.Errorf("vector/CVSS wrong: %+v %v", c.Vector, c.CVSS)
	}
	if c.EarliestSignal().Format("2006-01-02") != "2026-12-08" {
		t.Errorf("signal time = %v", c.EarliestSignal())
	}
	var exploited bool
	for _, s := range c.Signals {
		if s.Kind == SignalExploited {
			exploited = true
		}
	}
	if !exploited {
		t.Error("Exploited:Yes should produce an exploited signal")
	}
	if !strings.Contains(strings.Join(c.Platforms, ","), ".NET") {
		t.Errorf("platforms = %v", c.Platforms)
	}
	// since after the vuln's first publication date => skipped.
	got, _ = m.Fetch(context.Background(), time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), testNow)
	if len(got) != 0 {
		t.Errorf("window after publication should yield nothing, got %d", len(got))
	}
}

func TestTenableParsePage(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "tenable", "CVE-2026-142748.html"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := parseTenablePage(body)
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "CVE-2026-142748" || info.CVSS3 != 9.8 || !info.VoC {
		t.Errorf("bad info: %+v", info)
	}
	if !strings.Contains(strings.Join(info.Names, ","), "NemesIIS") {
		t.Errorf("names = %v", info.Names)
	}
	c := &Candidate{CVE: info.ID}
	info.Apply(c)
	if !c.Vector.PublicFacing() {
		t.Error("vector should be public-facing")
	}
	var voc bool
	for _, s := range c.Signals {
		if s.Source == "Tenable" && s.Kind == SignalExploited {
			voc = true
		}
	}
	if !voc {
		t.Errorf("VoC with 'mass exploitation' text should be an exploited signal: %+v", c.Signals)
	}
	if got := strings.Join(c.Platforms, ","); !strings.Contains(got, ".NET") {
		t.Errorf("platforms from description/CPE = %s", got)
	}
}

func TestTenableFormatChangeIsAnErrorNotAPanic(t *testing.T) {
	if _, err := parseTenablePage([]byte("<html>redesigned</html>")); err == nil {
		t.Error("expected an error when page data is missing")
	}
	if _, err := parseTenablePage([]byte(`<script id="__NEXT_DATA__" type="application/json">{"props":{}}</script>`)); err == nil {
		t.Error("expected an error when the record is missing")
	}
}

func TestClassifyWatchText(t *testing.T) {
	cases := []struct {
		txt  string
		want SignalKind
		ok   bool
	}{
		{"This unauthenticated RCE flaw in React has been exploited in the wild", SignalExploited, true},
		{"Corroborated claims of mass exploitation has been reported.", SignalExploited, true},
		{"Searchlight Cyber published a working one-request exploit", SignalPoC, true},
		{"PoCs turn Ruby2Shell into RCE. We are monitoring for any intelligence on exploitation.", SignalPoC, true},
		{"No known exploitation in the wild at this time", SignalPoC, true}, // not 'exploited'
		{"Vendor released a patch", "", false},
	}
	for _, c := range cases {
		got, ok := ClassifyWatchText(c.txt)
		if got != c.want || ok != c.ok {
			t.Errorf("ClassifyWatchText(%q) = %q,%v want %q,%v", c.txt, got, ok, c.want, c.ok)
		}
	}
}

func TestTenableWatchedCVEs(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("q")
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"total": 2, "hits": []map[string]string{{"_id": "cve-2026-1111"}, {"_id": "CVE-2026-2222"}}}})
	}))
	defer srv.Close()
	ids, err := (&TenableClient{URL: srv.URL}).WatchedCVEs(context.Background(), time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "CVE-2026-1111,CVE-2026-2222" {
		t.Errorf("ids = %v (should be normalized)", ids)
	}
	if gotQuery != "security_watches.established:([2026-12-01 TO 2026-12-10])" {
		t.Errorf("query = %q", gotQuery)
	}
}

func TestEPSSScores(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"data":[{"cve":"CVE-2026-142748","epss":"0.99064"}]}`))
	}))
	defer srv.Close()
	ids := make([]string, 120)
	for i := range ids {
		ids[i] = "CVE-2026-0001"
	}
	m, err := (&EPSSClient{URL: srv.URL}).Scores(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("120 ids should be batched in 3 requests of <=50, got %d", calls)
	}
	if m["CVE-2026-142748"] != 0.99064 {
		t.Errorf("scores = %v", m)
	}
}

func TestNVDLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cveId") != "CVE-2026-142748" || r.Header.Get("apiKey") != "k" {
			http.Error(w, "bad", 400)
			return
		}
		w.Write([]byte(`{"vulnerabilities":[{"cve":{"descriptions":[{"lang":"es","value":"x"},{"lang":"en","value":"Code injection in .NET"}],"metrics":{"cvssMetricV31":[{"cvssData":{"baseScore":9.8,"vectorString":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}}]}}}]}`))
	}))
	defer srv.Close()
	desc, score, vec, err := (&NVDClient{URL: srv.URL, APIKey: "k"}).Lookup(context.Background(), "CVE-2026-142748")
	if err != nil || desc != "Code injection in .NET" || score != 9.8 || !ParseVector(vec).PublicFacing() {
		t.Errorf("got %q %v %q %v", desc, score, vec, err)
	}
}

func TestSourceHTTPErrorsAreReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 503) }))
	defer srv.Close()
	if _, err := (&KEVClient{URL: srv.URL}).Fetch(context.Background(), time.Now()); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("err = %v", err)
	}
	if _, err := (&MSRCClient{URL: srv.URL}).Fetch(context.Background(), time.Now(), time.Now()); err == nil {
		t.Error("expected msrc error")
	}
}
