// Package securityjob runs the critical-CVE alert job (BOT_MODE=security).
package securityjob

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/dpeterka/history-slackbot/internal/config"
	"github.com/dpeterka/history-slackbot/internal/llm"
	"github.com/dpeterka/history-slackbot/internal/security"
	"github.com/dpeterka/history-slackbot/internal/slack"
)

// Run loads configuration from the environment and executes one polling cycle.
func Run(ctx context.Context) error {
	cfg, err := config.LoadSecurity()
	if err != nil {
		return fmt.Errorf("security config: %w", err)
	}
	log.Printf("security: starting (dry-run=%v triage=%v tenable=%v critical-channel=%v)",
		cfg.DryRun, cfg.Triage, cfg.UseTenable, cfg.CriticalWebhookURL != "")

	opts := security.DefaultOptions()
	opts.Rules = security.Rules{MinCVSS: cfg.MinCVSS, MinEPSS: cfg.MinEPSS}
	opts.Stale = time.Duration(cfg.StaleDays) * 24 * time.Hour
	opts.SeedFresh = time.Duration(cfg.SeedFreshHours) * time.Hour
	opts.MaxUrgent, opts.MaxCritical = cfg.MaxUrgent, cfg.MaxCritical

	p := &security.Pipeline{
		Opts: opts,
		KEV:  &security.KEVClient{},
		MSRC: &security.MSRCClient{},
		EPSS: &security.EPSSClient{},
		NVD:  &security.NVDClient{APIKey: cfg.NVDAPIKey},
	}
	if cfg.UseTenable {
		p.Tenable = &security.TenableClient{}
	}
	if cfg.Triage {
		p.Triage = &security.Triager{LLM: llm.NewClient(cfg.ClaudeAPIKey, cfg.ClaudeModel)}
	}

	if cfg.DryRun {
		// Replay the last N days against an in-memory store and print what
		// would have been posted. Nothing is sent to Slack.
		days := time.Duration(cfg.DryRunDays) * 24 * time.Hour
		mem := security.NewMemStore()
		_ = mem.SetCursor(ctx, time.Now().UTC().Add(-days))
		p.Store = mem
		p.Notify = dryNotifier{}
		p.Opts.Stale = days
		p.Opts.MaxUrgent, p.Opts.MaxCritical = 1000, 1000
		p.Opts.TenableBudget = 200 // a multi-week replay enriches many KEV entries
	} else {
		store, err := security.NewDynamoStore(ctx, cfg.StateTable)
		if err != nil {
			return err
		}
		p.Store = store
		p.Notify = &slack.SecurityNotifier{UrgentPoster: slack.NewPoster(cfg.UrgentWebhookURL)}
		if cfg.CriticalWebhookURL != "" {
			p.Notify.(*slack.SecurityNotifier).CriticalPoster = slack.NewPoster(cfg.CriticalWebhookURL)
		}
	}

	res, err := p.Run(ctx)
	if res != nil {
		log.Printf("security: done seeded=%v candidates=%d qualified=%d stale=%d already=%d posted(urgent=%d critical=%d) demoted=%d dropped=%d cursor-advanced=%v",
			res.Seeded, res.Candidates, res.Qualified, res.Stale, res.AlreadyAlerted,
			res.PostedUrgent, res.PostedCritical, res.Demoted, res.Dropped, res.CursorAdvanced)
		for _, e := range res.SourceErrors {
			log.Printf("security: source error: %v", e)
		}
	}
	if err != nil {
		return err
	}
	if len(res.SourceErrors) > 0 {
		// Alerts that were found were delivered, but a core source failed: exit
		// non-zero so the failure alarm fires and the cursor stays put.
		return fmt.Errorf("%d core source error(s); cursor not advanced", len(res.SourceErrors))
	}
	return nil
}

// dryNotifier prints messages instead of posting them.
type dryNotifier struct{}

func (dryNotifier) Urgent(_ context.Context, a *security.Alert) error {
	return printJSON("URGENT (main channel)", slack.FormatSecurityUrgent(a))
}

func (dryNotifier) CriticalDigest(_ context.Context, alerts []*security.Alert) error {
	return printJSON("CRITICAL digest (#security-news)", slack.FormatSecurityCriticalDigest(alerts))
}

func printJSON(label string, msg slack.SlackMessage) error {
	b, err := json.MarshalIndent(msg, "", "  ")
	if err != nil {
		return err
	}
	fmt.Printf("---- DRY RUN: %s ----\n%s\n", label, b)
	return nil
}
