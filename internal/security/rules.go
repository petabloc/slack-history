package security

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Rules decides how urgent a candidate is. The rules are deliberately strict:
//
//	EXTREMELY URGENT = exploited in the wild AND public-facing exploitable
//	                   (CVSS v3 AV:N/PR:N/UI:N) on a supported platform.
//	CRITICAL         = exploited but not public-facing (local priv-esc, needs
//	                   user interaction), OR not yet exploited but CVSS >= MinCVSS,
//	                   public-facing, and (EPSS >= MinEPSS or a public exploit,
//	                   or the vendor says it is publicly disclosed).
type Rules struct {
	MinCVSS float64
	MinEPSS float64
}

// DefaultRules are the thresholds validated in the replay experiment.
func DefaultRules() Rules { return Rules{MinCVSS: 9.0, MinEPSS: 0.3} }

// LevelAt evaluates c using only the signals observed at or before `at`.
func (r Rules) LevelAt(c *Candidate, at time.Time) (Level, string) {
	if len(c.Platforms) == 0 {
		return LevelNone, ""
	}
	kinds := map[SignalKind]bool{}
	var exploitedBy []string
	seen := map[string]bool{}
	for _, s := range c.Signals {
		if s.At.After(at) {
			continue
		}
		kinds[s.Kind] = true
		if s.Kind == SignalExploited && !seen[s.Source] {
			seen[s.Source] = true
			exploitedBy = append(exploitedBy, s.Source)
		}
	}
	pf := c.Vector.PublicFacing()

	if kinds[SignalExploited] {
		sort.Strings(exploitedBy)
		src := strings.Join(exploitedBy, " + ")
		if pf {
			return LevelUrgent, fmt.Sprintf("exploited in the wild (%s); network-reachable, no auth, no user interaction", src)
		}
		return LevelCritical, fmt.Sprintf("exploited in the wild (%s); not directly internet-exploitable", src)
	}
	if pf && c.CVSS >= r.MinCVSS && kinds[SignalCritical] {
		switch {
		case kinds[SignalPoC]:
			return LevelCritical, fmt.Sprintf("CVSS %.1f, public-facing, public exploit available", c.CVSS)
		case c.EPSS >= r.MinEPSS:
			return LevelCritical, fmt.Sprintf("CVSS %.1f, public-facing, EPSS %.0f%%", c.CVSS, c.EPSS*100)
		case kinds[SignalDisclosed]:
			return LevelCritical, fmt.Sprintf("CVSS %.1f, public-facing, publicly disclosed", c.CVSS)
		}
	}
	return LevelNone, ""
}

// FirstReached returns the earliest signal time at which c qualifies at level
// `l` or higher. ok is false if it never does.
func (r Rules) FirstReached(c *Candidate, l Level) (time.Time, bool) {
	times := make([]time.Time, 0, len(c.Signals))
	for _, s := range c.Signals {
		times = append(times, s.At)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	for _, t := range times {
		if cur, _ := r.LevelAt(c, t); cur >= l {
			return t, true
		}
	}
	return time.Time{}, false
}
