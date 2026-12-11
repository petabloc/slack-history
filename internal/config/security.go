package config

import "fmt"

// SecurityConfig configures the critical-CVE alert job (BOT_MODE=security).
type SecurityConfig struct {
	UrgentWebhookURL   string // main channel (SLACK_WEBHOOK_URL)
	CriticalWebhookURL string // secondary channel, e.g. #security-news
	ClaudeAPIKey       string
	ClaudeModel        string
	Triage             bool   // ask Claude to confirm relevance and summarize
	StateTable         string // DynamoDB table; empty => in-memory (dry run / local only)
	DryRun             bool   // print would-be messages instead of posting
	DryRunDays         int    // days of history to replay in a dry run
	MinCVSS            float64
	MinEPSS            float64
	StaleDays          int
	SeedFreshHours     int
	MaxUrgent          int
	MaxCritical        int
	UseTenable         bool
	NVDAPIKey          string
}

// LoadSecurity loads the security job configuration from the environment.
// Unlike Load, the Claude key is optional (triage is skipped without it).
func LoadSecurity() (*SecurityConfig, error) {
	cfg := &SecurityConfig{
		UrgentWebhookURL:   getEnvOrDefault("SLACK_WEBHOOK_URL", ""),
		CriticalWebhookURL: getEnvOrDefault("SECURITY_CRITICAL_WEBHOOK_URL", ""),
		ClaudeAPIKey:       getEnvOrDefault("CLAUDE_API_KEY", ""),
		ClaudeModel:        getEnvOrDefault("CLAUDE_MODEL", "claude-sonnet-5-5"),
		StateTable:         getEnvOrDefault("SECURITY_STATE_TABLE", ""),
		DryRun:             getEnvBool("SECURITY_DRY_RUN", false),
		DryRunDays:         getEnvInt("SECURITY_DRY_RUN_DAYS", 30),
		MinCVSS:            getEnvFloat("SECURITY_MIN_CVSS", 9.0),
		MinEPSS:            getEnvFloat("SECURITY_MIN_EPSS", 0.3),
		StaleDays:          getEnvInt("SECURITY_STALE_DAYS", 14),
		SeedFreshHours:     getEnvInt("SECURITY_SEED_FRESH_HOURS", 48),
		MaxUrgent:          getEnvInt("SECURITY_MAX_URGENT", 5),
		MaxCritical:        getEnvInt("SECURITY_MAX_CRITICAL", 10),
		UseTenable:         getEnvBool("SECURITY_USE_TENABLE", true),
		NVDAPIKey:          getEnvOrDefault("NVD_API_KEY", ""),
	}
	cfg.Triage = getEnvBool("SECURITY_TRIAGE", cfg.ClaudeAPIKey != "") && cfg.ClaudeAPIKey != ""

	if !cfg.DryRun {
		if cfg.UrgentWebhookURL == "" {
			return nil, fmt.Errorf("SLACK_WEBHOOK_URL is required (or set SECURITY_DRY_RUN=true)")
		}
		if cfg.StateTable == "" {
			return nil, fmt.Errorf("SECURITY_STATE_TABLE is required outside dry-run mode: without durable state every run would re-post")
		}
	}
	if cfg.StaleDays < 1 || cfg.DryRunDays < 1 {
		return nil, fmt.Errorf("SECURITY_STALE_DAYS and SECURITY_DRY_RUN_DAYS must be >= 1")
	}
	return cfg, nil
}
