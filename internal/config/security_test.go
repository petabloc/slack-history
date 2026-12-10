package config

import "testing"

func TestLoadSecurityRequiresStateAndWebhookOutsideDryRun(t *testing.T) {
	t.Setenv("SLACK_WEBHOOK_URL", "")
	t.Setenv("SECURITY_STATE_TABLE", "")
	t.Setenv("SECURITY_DRY_RUN", "")
	if _, err := LoadSecurity(); err == nil {
		t.Error("expected error without webhook")
	}
	t.Setenv("SLACK_WEBHOOK_URL", "https://hooks.example/x")
	if _, err := LoadSecurity(); err == nil {
		t.Error("without durable state every run would re-post: must refuse to start")
	}
	t.Setenv("SECURITY_STATE_TABLE", "tbl")
	cfg, err := LoadSecurity()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinCVSS != 9.0 || cfg.MinEPSS != 0.3 || cfg.StaleDays != 14 || cfg.MaxUrgent != 5 || cfg.MaxCritical != 10 || !cfg.UseTenable {
		t.Errorf("defaults = %+v", cfg)
	}
	if cfg.Triage {
		t.Error("triage must be off without a Claude key")
	}
}

func TestLoadSecurityDryRunNeedsNothing(t *testing.T) {
	t.Setenv("SLACK_WEBHOOK_URL", "")
	t.Setenv("SECURITY_STATE_TABLE", "")
	t.Setenv("SECURITY_DRY_RUN", "true")
	cfg, err := LoadSecurity()
	if err != nil || !cfg.DryRun || cfg.DryRunDays != 30 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestLoadSecurityTriageAndOverrides(t *testing.T) {
	t.Setenv("SECURITY_DRY_RUN", "true")
	t.Setenv("CLAUDE_API_KEY", "k")
	t.Setenv("SECURITY_MIN_CVSS", "8.5")
	t.Setenv("SECURITY_CRITICAL_WEBHOOK_URL", "https://hooks.example/sec")
	cfg, _ := LoadSecurity()
	if !cfg.Triage || cfg.MinCVSS != 8.5 || cfg.CriticalWebhookURL == "" {
		t.Errorf("cfg = %+v", cfg)
	}
	t.Setenv("SECURITY_TRIAGE", "false")
	if cfg, _ = LoadSecurity(); cfg.Triage {
		t.Error("SECURITY_TRIAGE=false should disable triage")
	}
	t.Setenv("SECURITY_STALE_DAYS", "0")
	if _, err := LoadSecurity(); err == nil {
		t.Error("stale days < 1 must be rejected")
	}
}
