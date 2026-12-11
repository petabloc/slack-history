# Security alerts (critical / zero-day CVEs)

A separate job (`BOT_MODE=security`) that checks for vulnerabilities needing immediate action on the platforms we run — **Linux, Windows, .NET, Python, Azure, AWS, Node.js, React** — and posts to Slack. Network-device vendors (Cisco, Juniper, etc.) are intentionally out of scope.

## What alerts, and where it goes

| Level | Rule | Destination |
|---|---|---|
| 🚨 **EXTREMELY URGENT** | Exploited in the wild (CISA KEV, Microsoft `Exploited:Yes`, or Tenable "Vulnerability of Concern") **and** public-facing exploitable: CVSS v3 `AV:N/PR:N/UI:N` | Main channel (`SLACK_WEBHOOK_URL`), one message each |
| 🔶 **CRITICAL** | Exploited but not directly internet-exploitable (local priv-esc, needs user interaction); **or** not yet exploited but CVSS ≥ 9, public-facing, and EPSS ≥ 0.3 / public exploit / publicly disclosed | `#security-news` (`SECURITY_CRITICAL_WEBHOOK_URL`), one digest per run |
| ⬆️ **ESCALATED** | A CVE posted as CRITICAL later becomes exploited and public-facing | Main channel |

If `SECURITY_CRITICAL_WEBHOOK_URL` is unset, CRITICAL alerts are logged and **never** sent to the main channel.

Expected volume (13-month backtest on CISA KEV): about 1 urgent and 3 critical per month.

## Sources
- **Microsoft MSRC CVRF API** — earliest for Windows/.NET/Azure (flags exploitation on release day, typically 12–35h before KEV).
- **CISA KEV** — completeness across all platforms.
- **Tenable CVE pages/search** — enrichment (CVSS vector, EPSS, curated watch list). *Unofficial, undocumented endpoints:* best-effort, the job works without them (falls back to NVD for the CVSS vector).
- **FIRST EPSS** — current exploit probability. **NVD** — fallback for CVSS vectors.
- **Claude (optional triage)** — confirms the flaw is relevant, writes the 2-line summary/action. It can only *demote* an urgent (never drop it) or drop a critical; on any failure the rule-based result is used.

## How it avoids spam
- **State** (DynamoDB): each CVE is claimed atomically per level; hourly runs, retries and overlapping windows never repost. A claim is released if the Slack post fails so the next run retries.
- **Cursor**: fetches everything since the last fully successful run (minus a 24h overlap), so an outage loses nothing.
- **Staleness gate**: only alerts if the CVE *first qualified* within `SECURITY_STALE_DAYS` (default 14); sources re-stamping old news (e.g. React2Shell) stay silent.
- **Cold start** (empty table): records history silently, but still alerts CVEs that first qualified within `SECURITY_SEED_FRESH_HOURS` (default 48; `0` = fully silent seed), so a deploy never swallows a brand-new zero-day.
- **Per-run caps**: `SECURITY_MAX_URGENT` (5) / `SECURITY_MAX_CRITICAL` (10); extras post on the next run.
- Untrusted feed text is escaped so it cannot produce `@channel` or links.

## Configuration
| Variable | Default | Notes |
|---|---|---|
| `BOT_MODE` | (daily) | set to `security` |
| `SLACK_WEBHOOK_URL` | — | main channel (required) |
| `SECURITY_CRITICAL_WEBHOOK_URL` | — | `#security-news` webhook |
| `SECURITY_STATE_TABLE` | — | DynamoDB table (required outside dry run) |
| `CLAUDE_API_KEY` / `SECURITY_TRIAGE` | — / on if key set | triage |
| `SECURITY_MIN_CVSS` / `SECURITY_MIN_EPSS` | 9.0 / 0.3 | not-yet-exploited critical leg |
| `SECURITY_STALE_DAYS` | 14 | |
| `SECURITY_USE_TENABLE` | true | |
| `SECURITY_DRY_RUN` / `SECURITY_DRY_RUN_DAYS` | false / 30 | print would-be messages, post nothing |

## Try it without posting anything
```bash
BOT_MODE=security SECURITY_DRY_RUN=true SECURITY_TRIAGE=false go run ./cmd/bot
```
Replays the last 30 days against the live feeds and prints the Slack payloads.

## Deploy
Terraform (`terraform/security.tf`) adds the DynamoDB table, a second task definition (same image, `BOT_MODE=security`), an hourly schedule, IAM for the table, and a failure alarm. Set `security_critical_webhook_url` in `terraform.tfvars` (the `#security-news` incoming webhook), push the image, then `terraform apply`. The first run seeds state silently. To pause alerts: `security_enabled = false`.
