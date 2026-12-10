package slack

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dpeterka/history-slackbot/internal/security"
)

func testAlert() *security.Alert {
	c := &security.Candidate{
		CVE:       "CVE-2026-142748",
		Title:     ".NET Framework Remote Code Execution",
		Platforms: []string{".NET", "Windows"},
		CVSS:      9.8,
		EPSS:      0.99,
		Vector:    security.ParseVector("AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"),
		KEVDue:    "2026-12-12",
		Signals:   []security.Signal{{At: time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC), Kind: security.SignalExploited, Source: "MSRC"}, {At: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), Kind: security.SignalExploited, Source: "CISA KEV", Detail: "CISA due 2026-12-12"}},
		Links:     []security.Link{{Name: "MSRC", URL: "https://msrc.microsoft.com/update-guide/vulnerability/CVE-2026-142748"}, {Name: "Tenable", URL: "https://www.tenable.com/cve/CVE-2026-142748"}},
	}
	return &security.Alert{Candidate: c, Level: security.LevelUrgent, Reason: "exploited in the wild (CISA KEV + MSRC); network-reachable, no auth, no user interaction",
		Summary: "Code injection in the ASP.NET compilation pipeline.", Action: "Patch IIS hosts.", FirstSeen: time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)}
}

// validateBlocks mirrors Slack's rules: every block needs non-empty text or elements.
func validateBlocks(t *testing.T, msg SlackMessage) {
	t.Helper()
	if len(msg.Blocks) == 0 || len(msg.Blocks) > 50 {
		t.Fatalf("block count %d", len(msg.Blocks))
	}
	for i, b := range msg.Blocks {
		switch b.Type {
		case "divider":
		case "context":
			if len(b.Elements) == 0 || b.Elements[0].Text == "" {
				t.Errorf("block %d: empty context", i)
			}
		default:
			if b.Text == nil || b.Text.Text == "" {
				t.Errorf("block %d (%s): empty text (Slack: invalid_blocks)", i, b.Type)
			} else if len([]rune(b.Text.Text)) > 3000 {
				t.Errorf("block %d: %d chars exceeds Slack's 3000 limit", i, len([]rune(b.Text.Text)))
			}
			if b.Type == "header" && len([]rune(b.Text.Text)) > 150 {
				t.Errorf("header is %d chars, Slack max is 150", len([]rune(b.Text.Text)))
			}
		}
	}
	if _, err := json.Marshal(msg); err != nil {
		t.Fatal(err)
	}
}

func TestFormatSecurityUrgent(t *testing.T) {
	msg := FormatSecurityUrgent(testAlert())
	validateBlocks(t, msg)
	raw, _ := json.Marshal(msg)
	s := string(raw)
	for _, want := range []string{"EXTREMELY URGENT", "CVE-2026-142748", "CVSS:* 9.8", "network, no auth, no user interaction", "EPSS:* 99%", "Do now", "MSRC (Dec 8)", "CISA KEV (Dec 9", "tenable.com/cve/CVE-2026-142748"} {
		if !strings.Contains(s, want) {
			t.Errorf("urgent message missing %q\n%s", want, s)
		}
	}
	if !strings.Contains(msg.Text, "CVE-2026-142748") {
		t.Errorf("fallback text = %q", msg.Text)
	}
}

func TestFormatSecurityUrgentEscalated(t *testing.T) {
	a := testAlert()
	a.Escalated = true
	raw, _ := json.Marshal(FormatSecurityUrgent(a))
	if !strings.Contains(string(raw), "ESCALATED") || !strings.Contains(string(raw), "Previously posted as CRITICAL") {
		t.Errorf("escalation not visible: %s", raw)
	}
}

func TestFormatEscapesUntrustedFeedText(t *testing.T) {
	a := testAlert()
	a.Title = "Pwn <!channel> <@U123> & <https://evil.example|click>"
	a.Summary = "ping <!here> now"
	a.Action = "<!everyone>"
	a.Reason = "x <!channel>"
	for name, msg := range map[string]SlackMessage{"urgent": FormatSecurityUrgent(a), "digest": FormatSecurityCriticalDigest([]*security.Alert{a})} {
		validateBlocks(t, msg)
		for _, bad := range []string{"<!channel>", "<@U123>", "<https://evil.example|click>"} {
			if strings.Contains(msg.Text, bad) {
				t.Errorf("%s: fallback text (parsed as mrkdwn by Slack) has live markup %q: %q", name, bad, msg.Text)
			}
		}
		raw, _ := json.Marshal(msg)
		// json escapes < as <, so decode texts and look at what Slack would see.
		var m struct {
			Blocks []struct {
				Text     *TextObject  `json:"text"`
				Elements []TextObject `json:"elements"`
			} `json:"blocks"`
		}
		json.Unmarshal(raw, &m)
		for _, b := range m.Blocks {
			var txt string
			if b.Text != nil {
				txt = b.Text.Text
			}
			for _, e := range b.Elements {
				txt += e.Text
			}
			for _, bad := range []string{"<!channel>", "<!here>", "<!everyone>", "<@U123>", "<https://evil.example|click>"} {
				if strings.Contains(txt, bad) {
					t.Errorf("%s: untrusted text produced live Slack markup %q in %q", name, bad, txt)
				}
			}
		}
	}
}

func TestFormatLongTextRespectsSlackLimits(t *testing.T) {
	a := testAlert()
	a.Title = strings.Repeat("A very long title ", 50)
	a.Summary = strings.Repeat("long summary ", 400)
	validateBlocks(t, FormatSecurityUrgent(a))
	validateBlocks(t, FormatSecurityCriticalDigest([]*security.Alert{a, a, a}))
}

func TestFormatSecurityCriticalDigest(t *testing.T) {
	a := testAlert()
	a.Level = security.LevelCritical
	b := testAlert()
	b.CVE, b.Title, b.Platforms = "CVE-2026-52910", "Linux Kernel BPF Reuseport Race Condition", []string{"Linux"}
	msg := FormatSecurityCriticalDigest([]*security.Alert{a, b})
	validateBlocks(t, msg)
	raw, _ := json.Marshal(msg)
	for _, want := range []string{"CRITICAL", "2 vulnerabilities", "CVE-2026-142748", "CVE-2026-52910"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("digest missing %q", want)
		}
	}
	if one := FormatSecurityCriticalDigest([]*security.Alert{a}); !strings.Contains(one.Text, "1 vulnerability ") {
		t.Errorf("singular header: %q", one.Text)
	}
}

type hook struct {
	srv  *httptest.Server
	mu   sync.Mutex
	body []string
}

func newHook(t *testing.T, status int) *hook {
	h := &hook{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.body = append(h.body, string(b))
		h.mu.Unlock()
		w.WriteHeader(status)
		w.Write([]byte("ok"))
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func TestSecurityNotifierRoutesByLevel(t *testing.T) {
	main, crit := newHook(t, 200), newHook(t, 200)
	n := &SecurityNotifier{UrgentPoster: NewPoster(main.srv.URL), CriticalPoster: NewPoster(crit.srv.URL)}
	ctx := context.Background()
	if err := n.Urgent(ctx, testAlert()); err != nil {
		t.Fatal(err)
	}
	if err := n.CriticalDigest(ctx, []*security.Alert{testAlert()}); err != nil {
		t.Fatal(err)
	}
	if len(main.body) != 1 || !strings.Contains(main.body[0], "EXTREMELY URGENT") {
		t.Errorf("main channel got %v", main.body)
	}
	if len(crit.body) != 1 || !strings.Contains(crit.body[0], "CRITICAL") || strings.Contains(crit.body[0], "EXTREMELY URGENT") {
		t.Errorf("critical channel got %v", crit.body)
	}
}

func TestCriticalNeverFallsBackToMainChannel(t *testing.T) {
	main := newHook(t, 200)
	n := &SecurityNotifier{UrgentPoster: NewPoster(main.srv.URL)} // no critical webhook configured
	if err := n.CriticalDigest(context.Background(), []*security.Alert{testAlert()}); err != nil {
		t.Fatalf("a missing critical webhook should be logged, not fail the run: %v", err)
	}
	if len(main.body) != 0 {
		t.Errorf("critical alerts leaked into the main channel: %v", main.body)
	}
}

func TestSecurityNotifierReportsSlackErrors(t *testing.T) {
	bad := newHook(t, 400)
	n := &SecurityNotifier{UrgentPoster: NewPoster(bad.srv.URL), CriticalPoster: NewPoster(bad.srv.URL)}
	if err := n.Urgent(context.Background(), testAlert()); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("err = %v", err)
	}
	if err := n.CriticalDigest(context.Background(), []*security.Alert{testAlert()}); err == nil {
		t.Error("expected error so the pipeline releases the claim")
	}
}
