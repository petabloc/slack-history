package security

import (
	"strings"
	"testing"
	"time"
)

func sig(at string, kind SignalKind, src string) Signal {
	t, _ := time.Parse("2006-01-02 15:04", at)
	return Signal{At: t, Kind: kind, Source: src}
}

func TestParseVectorAndPublicFacing(t *testing.T) {
	cases := []struct {
		in string
		pf bool
		nl bool
	}{
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", true, false},
		{"AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", true, false},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:U/C:H/I:H/A:H", false, false}, // needs a click
		{"CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H", false, false}, // needs auth
		{"CVSS:3.1/AV:L/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", false, false}, // local
		{"CVSS:3.1/AV:A/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", false, false}, // adjacent
		{"", false, true},
		{"garbage", false, true},
	}
	for _, c := range cases {
		v := ParseVector(c.in)
		if (v == nil) != c.nl {
			t.Errorf("ParseVector(%q) nil=%v, want %v", c.in, v == nil, c.nl)
		}
		if got := v.PublicFacing(); got != c.pf {
			t.Errorf("PublicFacing(%q) = %v, want %v", c.in, got, c.pf)
		}
	}
}

func TestRulesLevelAt(t *testing.T) {
	pf := ParseVector("AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H")
	local := ParseVector("AV:L/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H")
	r := DefaultRules()
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		c    Candidate
		want Level
	}{
		{"exploited + public-facing => urgent", Candidate{Platforms: []string{".NET"}, Vector: pf, Signals: []Signal{sig("2026-12-08 08:00", SignalExploited, "MSRC")}}, LevelUrgent},
		{"exploited + local => critical", Candidate{Platforms: []string{"Linux"}, Vector: local, Signals: []Signal{sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}}, LevelCritical},
		{"exploited + unknown vector => critical", Candidate{Platforms: []string{"Windows"}, Signals: []Signal{sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}}, LevelCritical},
		{"no platform => none", Candidate{Vector: pf, Signals: []Signal{sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}}, LevelNone},
		{"critical, public-facing, low EPSS, no PoC => none", Candidate{Platforms: []string{"Python"}, Vector: pf, CVSS: 9.8, EPSS: 0.05, Signals: []Signal{sig("2026-12-09 00:00", SignalCritical, "NVD")}}, LevelNone},
		{"critical + public-facing + EPSS => critical", Candidate{Platforms: []string{"Node.js"}, Vector: pf, CVSS: 9.8, EPSS: 0.6, Signals: []Signal{sig("2026-12-09 00:00", SignalCritical, "NVD")}}, LevelCritical},
		{"critical + public-facing + PoC => critical", Candidate{Platforms: []string{"React"}, Vector: pf, CVSS: 9.8, Signals: []Signal{sig("2026-12-09 00:00", SignalCritical, "NVD"), sig("2026-12-09 01:00", SignalPoC, "Tenable")}}, LevelCritical},
		{"critical + local + high EPSS => none (not public-facing)", Candidate{Platforms: []string{"Linux"}, Vector: local, CVSS: 9.8, EPSS: 0.9, Signals: []Signal{sig("2026-12-09 00:00", SignalCritical, "NVD")}}, LevelNone},
		{"CVSS below threshold => none", Candidate{Platforms: []string{"Azure"}, Vector: pf, CVSS: 8.1, EPSS: 0.9, Signals: []Signal{sig("2026-12-09 00:00", SignalCritical, "NVD")}}, LevelNone},
		{"PoC alone is not enough", Candidate{Platforms: []string{"React"}, Vector: pf, CVSS: 9.8, Signals: []Signal{sig("2026-12-09 00:00", SignalPoC, "Tenable")}}, LevelNone},
	}
	for _, tc := range cases {
		c := tc.c
		if got, why := r.LevelAt(&c, at); got != tc.want {
			t.Errorf("%s: got %v (%s), want %v", tc.name, got, why, tc.want)
		}
	}
}

func TestRulesIgnoreFutureSignals(t *testing.T) {
	pf := ParseVector("AV:N/PR:N/UI:N")
	c := &Candidate{Platforms: []string{".NET"}, Vector: pf, Signals: []Signal{sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}}
	early := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	if l, _ := DefaultRules().LevelAt(c, early); l != LevelNone {
		t.Errorf("a signal from the future must not count, got %v", l)
	}
}

func TestFirstReached(t *testing.T) {
	pf := ParseVector("AV:N/PR:N/UI:N")
	c := &Candidate{Platforms: []string{".NET"}, Vector: pf, CVSS: 9.8, EPSS: 0.9, Signals: []Signal{
		sig("2026-12-09 00:00", SignalExploited, "CISA KEV"),
		sig("2026-12-08 08:00", SignalExploited, "MSRC"),
		sig("2026-12-07 08:00", SignalCritical, "NVD"),
	}}
	r := DefaultRules()
	if tm, ok := r.FirstReached(c, LevelUrgent); !ok || tm.Format("2006-01-02 15:04") != "2026-12-08 08:00" {
		t.Errorf("urgent first reached = %v %v, want MSRC time", tm, ok)
	}
	if tm, ok := r.FirstReached(c, LevelCritical); !ok || tm.Format("2006-01-02 15:04") != "2026-12-07 08:00" {
		t.Errorf("critical first reached = %v %v", tm, ok)
	}
	if _, ok := r.FirstReached(&Candidate{Platforms: []string{"AWS"}}, LevelCritical); ok {
		t.Error("candidate with no signals never qualifies")
	}
}

func TestReasonMentionsSources(t *testing.T) {
	c := &Candidate{Platforms: []string{".NET"}, Vector: ParseVector("AV:N/PR:N/UI:N"), Signals: []Signal{
		sig("2026-12-08 08:00", SignalExploited, "MSRC"), sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}}
	_, why := DefaultRules().LevelAt(c, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if !strings.Contains(why, "MSRC") || !strings.Contains(why, "CISA KEV") {
		t.Errorf("reason %q should name both sources", why)
	}
}

func TestMatchPlatforms(t *testing.T) {
	cases := []struct {
		text string
		want string // comma-joined, "" for none
	}{
		{"Microsoft .NET Framework Code Injection", ".NET"},
		{"Microsoft Windows Buffer Overflow", "Windows"},
		{"Meta React Server Components Remote Code Execution", "React"},
		{"Node.js HTTP request smuggling", "Node.js"},
		{"Next.js middleware auth bypass", "Node.js,React"},
		{"Django SQL injection", "Python"},
		{"Linux Kernel BPF Reuseport Race Condition", "Linux"},
		{"Azure API Management Incorrect Authorization", "Azure"},
		{"AWS Labs MCP Server flaw", "AWS"},
		{"Ruby before 3.3.14 heap overflow for ISO-8859-1 or Windows-1252", ""}, // codepage, not the OS
		{"Azure Linux kernel package update", "Linux"},                          // distro, not the Azure platform
		{"Google Chrome V8 type confusion", ""},                                 // not ours
		{"Cisco IOS XE web UI privilege escalation", ""},                        // devices are out of scope
		{"Juniper Junos OS Evolved", ""},                                        // devices are out of scope
		{"Palo Alto PAN-OS SAML signature verification", ""},                    // devices are out of scope
		{"Acronis Backup Incorrect Authorization", ""},                          // product, not a platform
	}
	for _, c := range cases {
		if got := strings.Join(MatchPlatforms(c.text), ","); got != c.want {
			t.Errorf("MatchPlatforms(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestValidCVEAndMergeIgnoresBadIDs(t *testing.T) {
	for _, ok := range []string{"CVE-2026-142748", "CVE-2025-55182", "CVE-2024-1234"} {
		if !ValidCVE(ok) {
			t.Errorf("%s should be valid", ok)
		}
	}
	for _, bad := range []string{"", "cve-2026-1", "CVE-26-1", "CVE-2026-142748<!channel>", "CVE-2026-142748 ", "javascript:alert(1)"} {
		if ValidCVE(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
	s := Set{}
	s.Merge(&Candidate{CVE: "CVE-2026-1<!channel>"})
	if len(s) != 0 {
		t.Error("malformed CVE ids from feeds must be dropped")
	}
}

func TestSetMergeCombinesSources(t *testing.T) {
	s := Set{}
	s.Merge(&Candidate{CVE: "CVE-2026-142748", Platforms: []string{".NET"}, CVSS: 9.8, Signals: []Signal{sig("2026-12-08 08:00", SignalExploited, "MSRC")}})
	s.Merge(&Candidate{CVE: "CVE-2026-142748", Platforms: []string{"Windows"}, EPSS: 0.99, Vector: ParseVector("AV:N/PR:N/UI:N"), Signals: []Signal{sig("2026-12-09 00:00", SignalExploited, "CISA KEV")}})
	c := s["CVE-2026-142748"]
	if got := strings.Join(c.Platforms, ","); got != ".NET,Windows" {
		t.Errorf("platforms = %s", got)
	}
	if c.EPSS != 0.99 || c.Vector == nil || len(c.Signals) != 2 || strings.Join(c.Sources(), ",") != "CISA KEV,MSRC" {
		t.Errorf("merge incomplete: %+v", c)
	}
	if !c.EarliestSignal().Equal(time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("earliest = %v", c.EarliestSignal())
	}
}
