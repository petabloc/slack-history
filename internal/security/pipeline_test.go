package security

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)

// recorder is a Notifier that records alerts.
type recorder struct {
	mu        sync.Mutex
	urgent    []*Alert
	critical  [][]*Alert
	failUrg   bool
	failCrit  bool
	failCount int
}

func (r *recorder) Urgent(_ context.Context, a *Alert) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failUrg {
		r.failCount++
		return errors.New("slack down")
	}
	r.urgent = append(r.urgent, a)
	return nil
}

func (r *recorder) CriticalDigest(_ context.Context, alerts []*Alert) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failCrit {
		r.failCount++
		return errors.New("slack down")
	}
	r.critical = append(r.critical, alerts)
	return nil
}

func (r *recorder) urgentIDs() []string {
	var ids []string
	for _, a := range r.urgent {
		ids = append(ids, a.CVE)
	}
	sort.Strings(ids)
	return ids
}

func (r *recorder) criticalIDs() []string {
	var ids []string
	for _, d := range r.critical {
		for _, a := range d {
			ids = append(ids, a.CVE)
		}
	}
	sort.Strings(ids)
	return ids
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fixtureOpts struct {
	kevStatus  int // 0 = 200
	msrcStatus int // status for the MSRC monthly document; 0 = 200
}

// fixtureServer serves every upstream the pipeline talks to from testdata.
func fixtureServer(t *testing.T, fo fixtureOpts) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/kev.json", func(w http.ResponseWriter, r *http.Request) {
		if fo.kevStatus != 0 {
			http.Error(w, "boom", fo.kevStatus)
			return
		}
		w.Write(readFixture(t, "kev.json"))
	})
	mux.HandleFunc("/msrc/updates", func(w http.ResponseWriter, r *http.Request) {
		b := strings.ReplaceAll(string(readFixture(t, "msrc_updates.json")), "DOC_URL_SHOULD_NOT_BE_FETCHED", srv.URL+"/msrc/should-not-fetch")
		b = strings.ReplaceAll(b, "DOC_URL", srv.URL+"/msrc/doc")
		w.Write([]byte(b))
	})
	mux.HandleFunc("/msrc/doc", func(w http.ResponseWriter, r *http.Request) {
		if fo.msrcStatus != 0 {
			http.Error(w, "boom", fo.msrcStatus)
			return
		}
		w.Write(readFixture(t, "msrc_doc.json"))
	})
	mux.HandleFunc("/msrc/should-not-fetch", func(w http.ResponseWriter, r *http.Request) {
		t.Error("fetched an MSRC document that is outside the date window")
		http.NotFound(w, r)
	})
	mux.HandleFunc("/cve/api/v1/search", func(w http.ResponseWriter, r *http.Request) { w.Write(readFixture(t, "tenable_search.json")) })
	mux.HandleFunc("/cve/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/cve/")
		b, err := os.ReadFile(filepath.Join("testdata", "tenable", id+".html"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	})
	mux.HandleFunc("/epss", func(w http.ResponseWriter, r *http.Request) { w.Write(readFixture(t, "epss.json")) })
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newPipeline(t *testing.T, srv *httptest.Server, store Store, n Notifier) *Pipeline {
	t.Helper()
	opts := DefaultOptions()
	opts.Stale = 60 * 24 * time.Hour // fixtures span a month; staleness has its own test
	opts.PoliteDelay = 0
	return &Pipeline{
		Opts:    opts,
		KEV:     &KEVClient{URL: srv.URL + "/kev.json"},
		MSRC:    &MSRCClient{URL: srv.URL + "/msrc"},
		Tenable: &TenableClient{URL: srv.URL},
		EPSS:    &EPSSClient{URL: srv.URL + "/epss"},
		Store:   store,
		Notify:  n,
		Now:     func() time.Time { return testNow },
	}
}

func seededStore(t *testing.T) *MemStore {
	m := NewMemStore()
	_ = m.SetCursor(context.Background(), time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	return m
}

// The replay experiment's expected outcome over the recorded 30-day window:
// 3 EXTREMELY URGENT + 2 CRITICAL, and React2Shell (re-stamped old news) silent.
func TestPipelineReplayMatchesExperiment(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)

	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v (source errors: %v)", err, res.SourceErrors)
	}

	wantU := []string{"CVE-2026-131914", "CVE-2026-139934", "CVE-2026-142748"}
	wantC := []string{"CVE-2026-145693", "CVE-2026-52910"}
	if got := rec.urgentIDs(); strings.Join(got, ",") != strings.Join(wantU, ",") {
		t.Errorf("urgent = %v, want %v", got, wantU)
	}
	if got := rec.criticalIDs(); strings.Join(got, ",") != strings.Join(wantC, ",") {
		t.Errorf("critical = %v, want %v", got, wantC)
	}
	if len(rec.critical) != 1 {
		t.Errorf("critical alerts should arrive as ONE digest, got %d messages", len(rec.critical))
	}
	if store.Level("CVE-2025-55182") == LevelNone {
		t.Error("React2Shell should be recorded silently (stale), not forgotten")
	}
	if res.Stale == 0 {
		t.Error("expected the stale gate to catch React2Shell")
	}
	if !res.CursorAdvanced {
		t.Error("cursor should advance after a clean run")
	}
	for _, a := range rec.urgent {
		if a.Summary == "" || a.Action == "" {
			t.Errorf("%s: missing fallback summary/action", a.CVE)
		}
	}
	// The example CVE should be seen first via MSRC, with KEV corroborating.
	for _, a := range rec.urgent {
		if a.CVE == "CVE-2026-142748" {
			if a.FirstSeen.Format("2006-01-02 15:04") != "2026-12-08 08:00" {
				t.Errorf("first seen = %v, want MSRC time 2026-12-08 08:00", a.FirstSeen)
			}
			if got := strings.Join(a.Sources(), ","); !strings.Contains(got, "MSRC") || !strings.Contains(got, "CISA KEV") {
				t.Errorf("sources = %s, want MSRC and CISA KEV", got)
			}
			if !strings.Contains(strings.Join(a.Platforms, ","), ".NET") {
				t.Errorf("platforms = %v, want .NET", a.Platforms)
			}
		}
	}
}

func TestPipelineSecondRunPostsNothing(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := len(rec.urgent) + len(rec.critical)

	// Overlapping window + EventBridge double-fire: reset the cursor and run twice.
	for i := 0; i < 2; i++ {
		_ = store.SetCursor(context.Background(), time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
		res, err := p.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if res.PostedUrgent+res.PostedCritical != 0 {
			t.Errorf("run %d re-posted %d alerts", i+2, res.PostedUrgent+res.PostedCritical)
		}
		if res.AlreadyAlerted == 0 {
			t.Errorf("run %d: expected dedupe to catch already-alerted CVEs", i+2)
		}
	}
	if got := len(rec.urgent) + len(rec.critical); got != first {
		t.Errorf("total posts changed from %d to %d", first, got)
	}
}

func TestPipelineColdStartSeedsSilently(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := NewMemStore() // no cursor: first deploy / wiped table
	p := newPipeline(t, srv, store, rec)
	p.Opts.SeedFresh = 0 // fully silent seed
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Seeded || len(rec.urgent)+len(rec.critical) != 0 {
		t.Fatalf("cold start must not post: seeded=%v urgent=%d critical=%d", res.Seeded, len(rec.urgent), len(rec.critical))
	}
	if store.Level("CVE-2026-142748") != LevelUrgent {
		t.Error("cold start should record existing CVEs so they never post later")
	}
	if !res.CursorAdvanced {
		t.Error("cold start should set the cursor")
	}
	// A normal run afterwards finds nothing new.
	res, _ = p.Run(context.Background())
	if res.PostedUrgent+res.PostedCritical != 0 {
		t.Error("run after seeding must not post the seeded CVEs")
	}
}

func TestPipelineColdStartPostsFreshAlerts(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := NewMemStore()
	p := newPipeline(t, srv, store, rec)
	// NemesIIS (12-08) and the Linux kernel CVE (12-09) fall inside the window; the rest are older.
	p.Opts.SeedFresh = testNow.Sub(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Seeded || strings.Join(rec.urgentIDs(), ",") != "CVE-2026-142748" || strings.Join(rec.criticalIDs(), ",") != "CVE-2026-52910" {
		t.Fatalf("only fresh CVEs should post on a cold start: urgent=%v critical=%v", rec.urgentIDs(), rec.criticalIDs())
	}
	if store.Level("CVE-2026-139934") != LevelUrgent || store.Level("CVE-2026-145693") != LevelCritical {
		t.Error("older CVEs must still be recorded silently")
	}
	if res, _ = p.Run(context.Background()); res.PostedUrgent+res.PostedCritical != 0 {
		t.Error("the fresh CVE must not post twice")
	}
}

func TestPipelineStalenessGate(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	p.Opts.Stale = 14 * 24 * time.Hour // production default
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 131914 first reached urgent on 11-24, 16 days before the test clock: silent.
	for _, id := range rec.urgentIDs() {
		if id == "CVE-2026-131914" {
			t.Error("a CVE older than the stale window must not alert")
		}
	}
	if store.Level("CVE-2026-131914") != LevelUrgent {
		t.Error("stale CVE should still be recorded")
	}
}

func TestPipelineFailedPostIsRetried(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{failUrg: true}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)

	res, err := p.Run(context.Background())
	if err == nil {
		t.Fatal("expected an error when Slack posts fail")
	}
	if res.CursorAdvanced {
		t.Error("cursor must not advance after a failed post")
	}
	if store.Level("CVE-2026-142748") != LevelNone {
		t.Error("claim must be released after a failed post")
	}
	// Slack recovers: the next run posts everything exactly once.
	rec.failUrg = false
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rec.urgentIDs(); len(got) != 3 {
		t.Errorf("urgent after recovery = %v, want 3", got)
	}
}

func TestPipelineFailedDigestReleasesAllCriticals(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{failCrit: true}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if store.Level("CVE-2026-145693") != LevelNone || store.Level("CVE-2026-52910") != LevelNone {
		t.Error("critical claims must be released when the digest fails")
	}
	if store.Level("CVE-2026-142748") != LevelUrgent {
		t.Error("successfully posted urgent alerts must stay claimed")
	}
}

func TestPipelineEscalation(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := seededStore(t)
	// Pretend the example CVE was already posted as CRITICAL earlier.
	_, _, _ = store.Claim(context.Background(), "CVE-2026-142748", LevelCritical)
	p := newPipeline(t, srv, store, rec)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var found *Alert
	for _, a := range rec.urgent {
		if a.CVE == "CVE-2026-142748" {
			found = a
		}
	}
	if found == nil || !found.Escalated {
		t.Fatalf("expected an ESCALATED urgent alert, got %+v", found)
	}
	if store.Level("CVE-2026-142748") != LevelUrgent {
		t.Error("state should now be urgent")
	}
}

func TestPipelineRespectsPerRunCap(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	p.Opts.MaxUrgent = 1
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.urgent) != 1 {
		t.Fatalf("cap of 1: posted %d urgent", len(rec.urgent))
	}
	// Over-cap alerts were not claimed, so the next run delivers them.
	_ = store.SetCursor(context.Background(), time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	p.Opts.MaxUrgent = 5
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.urgent) != 3 {
		t.Errorf("after the cap lifts, urgent total = %d, want 3", len(rec.urgent))
	}
}

func TestPipelineCoreSourceFailureKeepsCursorButDeliversRest(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{kevStatus: 500})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("one core source failing is not fatal: %v", err)
	}
	if len(res.SourceErrors) != 1 {
		t.Errorf("source errors = %v", res.SourceErrors)
	}
	if res.CursorAdvanced {
		t.Error("cursor must not advance when a core source failed")
	}
	if len(rec.urgent) == 0 {
		t.Error("MSRC-sourced alerts should still be delivered")
	}
}

func TestPipelineAllCoreSourcesFailing(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{kevStatus: 500})
	p := newPipeline(t, srv, seededStore(t), &recorder{})
	p.MSRC = &MSRCClient{URL: srv.URL + "/nope"}
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("expected an error when every core source fails")
	}
}

func TestPipelineBothCoreSourcesDownStillAlertsFromTenable(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{kevStatus: 500, msrcStatus: 500})
	rec := &recorder{}
	store := seededStore(t)
	p := newPipeline(t, srv, store, rec)
	res, err := p.Run(context.Background())
	if err == nil {
		t.Error("the run must still be reported as failed so the alarm can fire")
	}
	if res.CursorAdvanced {
		t.Error("cursor must hold so the missed window is retried")
	}
	if len(rec.urgent) == 0 {
		t.Errorf("Tenable's watch list should still produce alerts with both core feeds down (source errors: %v)", res.SourceErrors)
	}
}

func TestPipelineWorksWithoutTenable(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	p := newPipeline(t, srv, seededStore(t), rec)
	p.Tenable = nil // unofficial source down/disabled
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// MSRC-covered alerts survive; KEV-only ones need Tenable/NVD for a vector.
	got := strings.Join(rec.urgentIDs(), ",")
	if !strings.Contains(got, "CVE-2026-142748") || !strings.Contains(got, "CVE-2026-139934") {
		t.Errorf("MSRC-backed urgents missing without Tenable: %v", got)
	}
}

type fakeLLM struct {
	resp string
	err  error
}

func (f fakeLLM) Complete(system, prompt string, maxTokens int) (string, error) { return f.resp, f.err }

func TestPipelineTriageDemotesUrgentAndDropsCritical(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	p := newPipeline(t, srv, seededStore(t), rec)
	p.Triage = &Triager{LLM: fakeLLM{resp: "```json\n" + `{"verdicts":[
	 {"cve":"CVE-2026-142748","relevant":true,"summary":"Code injection in ASP.NET.","action":"Patch IIS hosts."},
	 {"cve":"CVE-2026-131914","relevant":false,"summary":"x","action":"y"},
	 {"cve":"CVE-2026-52910","relevant":false,"summary":"x","action":"y"}]}` + "\n```"}}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Demoted != 1 || res.Dropped != 1 {
		t.Errorf("demoted=%d dropped=%d, want 1/1", res.Demoted, res.Dropped)
	}
	urg := strings.Join(rec.urgentIDs(), ",")
	if strings.Contains(urg, "CVE-2026-131914") {
		t.Error("an urgent judged irrelevant must be demoted out of the urgent channel")
	}
	if !strings.Contains(strings.Join(rec.criticalIDs(), ","), "CVE-2026-131914") {
		t.Error("a demoted urgent must still reach a human (critical digest), never vanish")
	}
	if strings.Contains(strings.Join(rec.criticalIDs(), ","), "CVE-2026-52910") {
		t.Error("an irrelevant critical should be dropped")
	}
	for _, a := range rec.urgent {
		if a.CVE == "CVE-2026-142748" && a.Summary != "Code injection in ASP.NET." {
			t.Errorf("triage summary not applied: %q", a.Summary)
		}
	}
}

func TestPipelineTriageFailureFallsBackToRules(t *testing.T) {
	srv := fixtureServer(t, fixtureOpts{})
	rec := &recorder{}
	p := newPipeline(t, srv, seededStore(t), rec)
	p.Triage = &Triager{LLM: fakeLLM{err: errors.New("anthropic 529")}}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.urgent) != 3 || len(rec.criticalIDs()) != 2 {
		t.Errorf("an LLM outage must not suppress alerts: urgent=%d critical=%d", len(rec.urgent), len(rec.criticalIDs()))
	}
}
