package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/dpeterka/history-slackbot/internal/security"
)

// SecurityNotifier routes security alerts: EXTREMELY URGENT to the main
// channel, CRITICAL digests to the secondary channel (#security-news).
type SecurityNotifier struct {
	UrgentPoster   *Poster
	CriticalPoster *Poster // nil => critical alerts are logged, never sent to the main channel
}

var _ security.Notifier = (*SecurityNotifier)(nil)

// Urgent posts one EXTREMELY URGENT alert to the main channel.
func (n *SecurityNotifier) Urgent(ctx context.Context, a *security.Alert) error {
	return n.UrgentPoster.postMessage(ctx, FormatSecurityUrgent(a))
}

// CriticalDigest posts one digest of CRITICAL alerts to the secondary channel.
func (n *SecurityNotifier) CriticalDigest(ctx context.Context, alerts []*security.Alert) error {
	if n.CriticalPoster == nil {
		log.Printf("security: %d critical alert(s) not posted: SECURITY_CRITICAL_WEBHOOK_URL is not set", len(alerts))
		return nil
	}
	return n.CriticalPoster.postMessage(ctx, FormatSecurityCriticalDigest(alerts))
}

// escapeMrkdwn neutralizes Slack control characters in untrusted feed text so
// it cannot create mentions (<!channel>), links or formatting.
func escapeMrkdwn(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// plain makes untrusted text safe for plain_text fields (headers): they do not
// parse markup, but angle brackets are swapped for lookalikes so nothing in the
// text can ever be mistaken for a mention or link.
func plain(s string) string {
	return strings.NewReplacer("<", "‹", ">", "›", "\n", " ").Replace(s)
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func vectorText(v *security.Vector) string {
	if v.PublicFacing() {
		return "network, no auth, no user interaction"
	}
	return ""
}

func linksText(a *security.Alert) string {
	var parts []string
	for _, l := range a.Links {
		parts = append(parts, fmt.Sprintf("<%s|%s>", l.URL, escapeMrkdwn(l.Name)))
	}
	return strings.Join(parts, " · ")
}

func signalsText(a *security.Alert) string {
	type key struct{ src, detail string }
	seen := map[key]bool{}
	var out []string
	sigs := append([]security.Signal(nil), a.Signals...)
	sort.Slice(sigs, func(i, j int) bool { return sigs[i].At.Before(sigs[j].At) })
	for _, s := range sigs {
		if s.Kind != security.SignalExploited && s.Kind != security.SignalDisclosed {
			continue
		}
		k := key{s.Source, string(s.Kind)}
		if seen[k] {
			continue
		}
		seen[k] = true
		txt := fmt.Sprintf("%s (%s)", s.Source, s.At.Format("Jan 2"))
		if s.Detail != "" && s.Source == "CISA KEV" {
			txt = fmt.Sprintf("%s (%s, %s)", s.Source, s.At.Format("Jan 2"), escapeMrkdwn(s.Detail))
		}
		out = append(out, txt)
	}
	return strings.Join(out, ", ")
}

// FormatSecurityUrgent builds the EXTREMELY URGENT message.
func FormatSecurityUrgent(a *security.Alert) SlackMessage {
	prefix := "🚨 EXTREMELY URGENT"
	if a.Escalated {
		prefix = "⬆️ ESCALATED → EXTREMELY URGENT"
	}
	title := a.Title
	if title == "" {
		title = a.CVE
	}
	header := clip(plain(fmt.Sprintf("%s — %s", prefix, title)), 148)

	meta := fmt.Sprintf("*%s* · %s\n*Platforms:* %s", a.CVE, escapeMrkdwn(clip(title, 160)), escapeMrkdwn(strings.Join(a.Platforms, ", ")))
	if a.CVSS > 0 {
		meta += fmt.Sprintf("   *CVSS:* %.1f", a.CVSS)
		if vt := vectorText(a.Vector); vt != "" {
			meta += " (" + vt + ")"
		}
	}
	if a.EPSS > 0 {
		meta += fmt.Sprintf("   *EPSS:* %.0f%%", a.EPSS*100)
	}

	why := "*Why you're seeing this:* " + escapeMrkdwn(a.Reason)
	if s := signalsText(a); s != "" {
		why += "\nConfirmed by: " + s
	}
	if a.Escalated {
		why += "\nPreviously posted as CRITICAL; now exploited in the wild."
	}
	if a.Vector.PublicFacing() {
		why += "\nReachable over the network with no authentication: urgent if this runs internet-facing."
	}
	body := why +
		"\n*What it is:* " + escapeMrkdwn(a.Summary) +
		"\n*Do now:* " + escapeMrkdwn(a.Action)

	blocks := []Block{
		{Type: "header", Text: &TextObject{Type: "plain_text", Text: header}},
		{Type: "section", Text: &TextObject{Type: "mrkdwn", Text: clip(meta, 2900)}},
		{Type: "section", Text: &TextObject{Type: "mrkdwn", Text: clip(body, 2900)}},
	}
	if l := linksText(a); l != "" {
		blocks = append(blocks, Block{Type: "context", Elements: []TextObject{{Type: "mrkdwn", Text: "Sources: " + l}}})
	}
	blocks = append(blocks,
		Block{Type: "context", Elements: []TextObject{{Type: "mrkdwn", Text: fmt.Sprintf("Security Watch · first seen %s UTC · summary may be AI-generated, verify against the vendor advisory", a.FirstSeen.UTC().Format("2006-01-02 15:04"))}}},
		Block{Type: "divider"},
	)
	return SlackMessage{Text: clip(escapeMrkdwn(fmt.Sprintf("%s: %s %s", prefix, a.CVE, title)), 200), Blocks: blocks}
}

// FormatSecurityCriticalDigest builds one compact message listing CRITICAL alerts.
func FormatSecurityCriticalDigest(alerts []*security.Alert) SlackMessage {
	noun := "vulnerabilities"
	if len(alerts) == 1 {
		noun = "vulnerability"
	}
	header := fmt.Sprintf("🔶 CRITICAL — %d %s to patch soon", len(alerts), noun)
	blocks := []Block{{Type: "header", Text: &TextObject{Type: "plain_text", Text: header}}}
	for _, a := range alerts {
		title := a.Title
		if title == "" {
			title = a.CVE
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "*%s* · %s · _%s_\n", a.CVE, escapeMrkdwn(clip(title, 120)), escapeMrkdwn(strings.Join(a.Platforms, ", ")))
		fmt.Fprintf(&sb, "%s", escapeMrkdwn(a.Reason))
		if a.CVSS > 0 {
			fmt.Fprintf(&sb, " · CVSS %.1f", a.CVSS)
		}
		if a.EPSS > 0 {
			fmt.Fprintf(&sb, " · EPSS %.0f%%", a.EPSS*100)
		}
		fmt.Fprintf(&sb, "\n%s %s", escapeMrkdwn(a.Summary), escapeMrkdwn(a.Action))
		if l := linksText(a); l != "" {
			sb.WriteString("\n" + l)
		}
		blocks = append(blocks, Block{Type: "section", Text: &TextObject{Type: "mrkdwn", Text: clip(sb.String(), 2900)}})
	}
	blocks = append(blocks, Block{Type: "context", Elements: []TextObject{{Type: "mrkdwn", Text: "Security Watch · summaries may be AI-generated, verify against the vendor advisory"}}})
	return SlackMessage{Text: header, Blocks: blocks}
}

// postMessage posts a message to the poster's webhook.
func (p *Poster) postMessage(ctx context.Context, msg SlackMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal message: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Slack webhook returned status %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}
