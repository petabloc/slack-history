// Package security detects zero-day / critical CVEs that need immediate action
// for the platforms the company runs, and routes them to Slack.
package security

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// Level is the urgency of an alert.
type Level int

const (
	LevelNone     Level = iota
	LevelCritical       // separate (#security-news) channel
	LevelUrgent         // main channel
)

func (l Level) String() string {
	switch l {
	case LevelUrgent:
		return "EXTREMELY URGENT"
	case LevelCritical:
		return "CRITICAL"
	}
	return "NONE"
}

// SignalKind describes what a source told us about a CVE.
type SignalKind string

const (
	SignalExploited SignalKind = "exploited" // exploited in the wild
	SignalDisclosed SignalKind = "disclosed" // publicly disclosed (vendor says so)
	SignalCritical  SignalKind = "critical"  // vendor/NVD critical severity
	SignalPoC       SignalKind = "poc"       // public exploit/PoC reported
)

// Signal is one observation about a CVE from one source at a point in time.
type Signal struct {
	At     time.Time
	Kind   SignalKind
	Source string
	Detail string
}

// Link is a reference shown in the Slack message.
type Link struct {
	Name string
	URL  string
}

// Vector holds the CVSS v3 exploitability metrics we use.
type Vector struct {
	AV, PR, UI string // single-letter metric values, e.g. "N"
}

var vectorMetric = regexp.MustCompile(`(AV|PR|UI):([A-Z])`)

// ParseVector extracts AV/PR/UI from a CVSS v3 vector string (with or without
// the "CVSS:3.x/" prefix). It returns nil if the string has no such metrics.
func ParseVector(s string) *Vector {
	m := vectorMetric.FindAllStringSubmatch(s, -1)
	if len(m) == 0 {
		return nil
	}
	v := &Vector{}
	for _, x := range m {
		switch x[1] {
		case "AV":
			v.AV = x[2]
		case "PR":
			v.PR = x[2]
		case "UI":
			v.UI = x[2]
		}
	}
	return v
}

// PublicFacing reports whether the flaw is reachable over the network without
// authentication or user interaction, i.e. exploitable against an
// internet-facing instance of the affected software.
func (v *Vector) PublicFacing() bool {
	return v != nil && v.AV == "N" && v.PR == "N" && v.UI == "N"
}

// Candidate is everything we know about one CVE, merged across sources.
type Candidate struct {
	CVE         string
	Title       string
	Description string
	Platforms   []string
	Vector      *Vector
	CVSS        float64
	EPSS        float64 // 0 = unknown
	Signals     []Signal
	Links       []Link
	KEVDue      string
}

// AddPlatforms merges platform names, keeping the list sorted and unique.
func (c *Candidate) AddPlatforms(p ...string) {
	set := map[string]bool{}
	for _, x := range c.Platforms {
		set[x] = true
	}
	for _, x := range p {
		set[x] = true
	}
	c.Platforms = c.Platforms[:0]
	for x := range set {
		c.Platforms = append(c.Platforms, x)
	}
	sort.Strings(c.Platforms)
}

// AddLink appends a link unless one with the same URL exists.
func (c *Candidate) AddLink(name, url string) {
	for _, l := range c.Links {
		if l.URL == url {
			return
		}
	}
	c.Links = append(c.Links, Link{Name: name, URL: url})
}

// Sources returns the distinct source names that produced a signal.
func (c *Candidate) Sources() []string {
	set := map[string]bool{}
	for _, s := range c.Signals {
		set[s.Source] = true
	}
	var out []string
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// EarliestSignal returns the earliest signal time (zero if none).
func (c *Candidate) EarliestSignal() time.Time {
	var t time.Time
	for _, s := range c.Signals {
		if t.IsZero() || s.At.Before(t) {
			t = s.At
		}
	}
	return t
}

// Set merges candidates by CVE id.
type Set map[string]*Candidate

var cveID = regexp.MustCompile(`^CVE-\d{4}-\d{4,9}$`)

// ValidCVE reports whether s is a well-formed CVE id. Ids come from third-party
// feeds and end up in URLs and Slack text, so malformed ones are ignored.
func ValidCVE(s string) bool { return cveID.MatchString(s) }

// Merge adds c into the set, merging with an existing entry for the same CVE.
// Candidates with malformed ids are ignored.
func (s Set) Merge(c *Candidate) {
	if !ValidCVE(c.CVE) {
		return
	}
	cur, ok := s[c.CVE]
	if !ok {
		s[c.CVE] = c
		return
	}
	if cur.Title == "" {
		cur.Title = c.Title
	}
	if cur.Description == "" {
		cur.Description = c.Description
	}
	cur.AddPlatforms(c.Platforms...)
	if cur.Vector == nil {
		cur.Vector = c.Vector
	}
	if c.CVSS > cur.CVSS {
		cur.CVSS = c.CVSS
	}
	if c.EPSS > cur.EPSS {
		cur.EPSS = c.EPSS
	}
	if cur.KEVDue == "" {
		cur.KEVDue = c.KEVDue
	}
	cur.Signals = append(cur.Signals, c.Signals...)
	for _, l := range c.Links {
		cur.AddLink(l.Name, l.URL)
	}
}

// Alert is a candidate that qualified for posting.
type Alert struct {
	*Candidate
	Level     Level
	Reason    string
	Escalated bool // previously alerted at a lower level
	Summary   string
	Action    string
	FirstSeen time.Time
}

// normalizeCVE upper-cases and trims a CVE id.
func normalizeCVE(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }
