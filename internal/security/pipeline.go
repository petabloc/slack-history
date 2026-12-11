package security

import (
	"context"
	"fmt"
	"log"
	"sort"
	"time"
)

// Notifier delivers alerts. Urgent alerts go to the main channel one message
// each; critical alerts go to the secondary channel as one digest per run.
type Notifier interface {
	Urgent(ctx context.Context, a *Alert) error
	CriticalDigest(ctx context.Context, alerts []*Alert) error
}

// Options tunes a pipeline run.
type Options struct {
	Rules         Rules
	Stale         time.Duration // ignore CVEs that first qualified longer ago than this
	SeedFresh     time.Duration // on a cold start, still alert CVEs that first qualified within this window (0 = seed fully silent)
	Overlap       time.Duration // re-fetch window before the cursor (dedupe makes this safe)
	MaxUrgent     int           // per-run cap; extras wait for the next run
	MaxCritical   int
	TenableBudget int           // max Tenable page lookups per run
	NVDBudget     int           // max NVD fallback lookups per run
	PoliteDelay   time.Duration // pause between Tenable/NVD lookups
}

// DefaultOptions are the values validated in the replay experiment.
func DefaultOptions() Options {
	return Options{
		Rules:         DefaultRules(),
		Stale:         14 * 24 * time.Hour,
		SeedFresh:     48 * time.Hour,
		Overlap:       24 * time.Hour,
		MaxUrgent:     5,
		MaxCritical:   10,
		TenableBudget: 40,
		NVDBudget:     5,
		PoliteDelay:   300 * time.Millisecond,
	}
}

// Pipeline wires sources, rules, triage, state and delivery together.
type Pipeline struct {
	Opts    Options
	KEV     *KEVClient
	MSRC    *MSRCClient
	Tenable *TenableClient // optional
	EPSS    *EPSSClient    // optional
	NVD     *NVDClient     // optional
	Triage  *Triager       // optional
	Store   Store
	Notify  Notifier
	Now     func() time.Time
}

// Result summarizes a run (also useful in tests and logs).
type Result struct {
	Seeded         bool
	Candidates     int
	Qualified      int
	Stale          int
	AlreadyAlerted int
	PostedUrgent   int
	PostedCritical int
	Demoted        int
	Dropped        int
	SourceErrors   []error
	PostErrors     []error
	CursorAdvanced bool
}

// Run executes one polling cycle.
func (p *Pipeline) Run(ctx context.Context) (*Result, error) {
	now := p.now()
	res := &Result{}

	cursor, found, err := p.Store.Cursor(ctx)
	if err != nil {
		return res, err
	}
	res.Seeded = !found
	since := now.Add(-p.Opts.Stale)
	if found {
		since = cursor.Add(-p.Opts.Overlap)
	}

	// 1. Fetch from the core sources. A failure of either blocks the cursor
	// from advancing so the next run retries the same window.
	set := Set{}
	coreFailed := 0
	if kev, err := p.KEV.Fetch(ctx, since); err != nil {
		res.SourceErrors = append(res.SourceErrors, err)
		coreFailed++
	} else {
		for _, c := range kev {
			set.Merge(c)
		}
	}
	// MSRC may return partial results alongside an error (one monthly document
	// failed): use what it returned, but still count the source as failed so the
	// cursor holds and the missed window is retried.
	ms, err := p.MSRC.Fetch(ctx, since, now)
	if err != nil {
		res.SourceErrors = append(res.SourceErrors, err)
		coreFailed++
	}
	for _, c := range ms {
		set.Merge(c)
	}
	if coreFailed == 2 {
		// Keep going: the Tenable watch list can still surface an alert. The
		// run is reported as failed at the end.
		log.Printf("security: all core sources failed; continuing with the remaining sources")
	}
	budget := p.Opts.TenableBudget
	if p.Tenable != nil {
		ids, err := p.Tenable.WatchedCVEs(ctx, since, now)
		if err != nil {
			log.Printf("security: tenable watch list unavailable (non-fatal): %v", err)
		}
		for _, id := range ids {
			if _, ok := set[id]; ok || budget <= 0 {
				continue
			}
			c := &Candidate{CVE: id}
			if info, err := p.Tenable.GetCVE(ctx, id); err != nil {
				log.Printf("security: tenable %s: %v", id, err)
			} else {
				info.Apply(c)
				set.Merge(c)
			}
			budget--
			p.sleep(ctx)
		}
	}
	res.Candidates = len(set)

	// 2. Enrich: platforms/vector/description from Tenable then NVD; EPSS.
	p.enrich(ctx, set, &budget)

	// 3. Evaluate rules and the staleness gate.
	type elig struct {
		c     *Candidate
		lvl   Level
		why   string
		first time.Time
	}
	var el []elig
	for _, c := range set {
		lvl, why := p.Opts.Rules.LevelAt(c, now)
		if lvl == LevelNone {
			continue
		}
		res.Qualified++
		first, _ := p.Opts.Rules.FirstReached(c, lvl)
		oldNews := now.Sub(first) > p.Opts.Stale
		if res.Seeded {
			// Cold start: record history silently, but a CVE that qualified within
			// the freshness window is exactly what the job exists for, so it posts.
			oldNews = p.Opts.SeedFresh <= 0 || now.Sub(first) > p.Opts.SeedFresh
		}
		if oldNews {
			if !res.Seeded {
				res.Stale++
			}
			// Record silently so a source re-stamping old news never re-triggers it.
			if _, _, err := p.Store.Claim(ctx, c.CVE, lvl); err != nil {
				return res, err
			}
			continue
		}
		el = append(el, elig{c, lvl, why, first})
	}
	sort.Slice(el, func(i, j int) bool {
		if el[i].lvl != el[j].lvl {
			return el[i].lvl > el[j].lvl
		}
		if !el[i].first.Equal(el[j].first) {
			return el[i].first.Before(el[j].first)
		}
		return el[i].c.CVE < el[j].c.CVE
	})

	// 4. Claim (dedupe). Cold start records state without posting.
	type claim struct {
		a       *Alert
		prev    Level // level stored before this claim
		claimed Level // level this claim stored (a triage demotion does not change it)
	}
	var claims []claim
	nU, nC := 0, 0
	for _, e := range el {
		if e.lvl == LevelUrgent && nU >= p.Opts.MaxUrgent || e.lvl == LevelCritical && nC >= p.Opts.MaxCritical {
			continue // over the per-run cap: not claimed, so a later run posts it
		}
		ok, prev, err := p.Store.Claim(ctx, e.c.CVE, e.lvl)
		if err != nil {
			return res, err
		}
		if !ok {
			res.AlreadyAlerted++
			continue
		}
		if e.lvl == LevelUrgent {
			nU++
		} else {
			nC++
		}
		claims = append(claims, claim{&Alert{Candidate: e.c, Level: e.lvl, Reason: e.why, Escalated: prev != LevelNone && prev < e.lvl, FirstSeen: e.first}, prev, e.lvl})
	}

	// 5. Triage and summaries.
	alerts := make([]*Alert, len(claims))
	for i, c := range claims {
		alerts[i] = c.a
	}
	verdicts, err := p.Triage.Triage(alerts)
	if err != nil {
		log.Printf("security: %v (continuing with rule-based text)", err)
	}
	var out []claim
	for _, c := range claims {
		a := c.a
		if v, ok := verdicts[a.CVE]; ok {
			a.Summary, a.Action = v.Summary, v.Action
			if !v.Relevant {
				if a.Level == LevelUrgent {
					a.Level = LevelCritical // never silently drop an urgent: demote for a human to judge
					a.Reason += "; triage: platform relevance unclear"
					res.Demoted++
				} else {
					log.Printf("security: dropping %s (triage: not relevant)", a.CVE)
					res.Dropped++
					continue
				}
			}
		}
		if a.Summary == "" || a.Action == "" {
			s, ac := FallbackText(a)
			if a.Summary == "" {
				a.Summary = s
			}
			if a.Action == "" {
				a.Action = ac
			}
		}
		out = append(out, c)
	}

	// 6. Deliver. Failed posts release their claim so the next run retries.
	var crit []claim
	for _, c := range out {
		if c.a.Level == LevelUrgent {
			if err := p.Notify.Urgent(ctx, c.a); err != nil {
				res.PostErrors = append(res.PostErrors, fmt.Errorf("%s: %w", c.a.CVE, err))
				p.release(ctx, c.a.CVE, c.claimed, c.prev)
				continue
			}
			res.PostedUrgent++
		} else {
			crit = append(crit, c)
		}
	}
	if len(crit) > 0 {
		list := make([]*Alert, len(crit))
		for i, c := range crit {
			list[i] = c.a
		}
		if err := p.Notify.CriticalDigest(ctx, list); err != nil {
			res.PostErrors = append(res.PostErrors, fmt.Errorf("critical digest: %w", err))
			for _, c := range crit {
				p.release(ctx, c.a.CVE, c.claimed, c.prev)
			}
		} else {
			res.PostedCritical += len(crit)
		}
	}

	// 7. Advance the cursor only if everything succeeded.
	if coreFailed == 0 && len(res.PostErrors) == 0 {
		if err := p.Store.SetCursor(ctx, now); err != nil {
			return res, err
		}
		res.CursorAdvanced = true
	}
	if len(res.PostErrors) > 0 {
		return res, fmt.Errorf("%d alert post(s) failed: %v", len(res.PostErrors), res.PostErrors)
	}
	if coreFailed == 2 {
		return res, fmt.Errorf("all core sources failed: %v", res.SourceErrors)
	}
	return res, nil
}

// release undoes a claim so the next run retries the alert.
func (p *Pipeline) release(ctx context.Context, cve string, claimed, prev Level) {
	if err := p.Store.Release(ctx, cve, claimed, prev); err != nil {
		log.Printf("security: release %s: %v", cve, err)
	}
}

func (p *Pipeline) enrich(ctx context.Context, set Set, tenableBudget *int) {
	nvdBudget := p.Opts.NVDBudget
	for _, c := range set {
		needs := len(c.Platforms) == 0 || c.Vector == nil || c.Description == ""
		if !needs {
			continue
		}
		if p.Tenable != nil && *tenableBudget > 0 {
			*tenableBudget--
			if info, err := p.Tenable.GetCVE(ctx, c.CVE); err != nil {
				log.Printf("security: tenable %s: %v", c.CVE, err)
			} else {
				info.Apply(c)
			}
			p.sleep(ctx)
		}
		if c.Vector == nil && p.NVD != nil && nvdBudget > 0 {
			nvdBudget--
			if desc, score, vec, err := p.NVD.Lookup(ctx, c.CVE); err != nil {
				log.Printf("security: nvd %s: %v", c.CVE, err)
			} else {
				if c.Description == "" {
					c.Description = desc
				}
				if score > c.CVSS {
					c.CVSS = score
				}
				c.Vector = ParseVector(vec)
				c.AddPlatforms(MatchPlatforms(desc)...)
			}
			p.sleep(ctx)
		}
		if len(c.Platforms) == 0 {
			c.AddPlatforms(MatchPlatforms(c.Title + " " + c.Description)...)
		}
	}
	if p.EPSS != nil {
		var ids []string
		for id, c := range set {
			if len(c.Platforms) > 0 {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		scores, err := p.EPSS.Scores(ctx, ids)
		if err != nil {
			log.Printf("security: epss unavailable (non-fatal): %v", err)
		}
		for id, s := range scores {
			if c := set[id]; c != nil && s > c.EPSS {
				c.EPSS = s
			}
		}
	}
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now().UTC()
}

func (p *Pipeline) sleep(ctx context.Context) {
	if p.Opts.PoliteDelay <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(p.Opts.PoliteDelay):
	}
}
