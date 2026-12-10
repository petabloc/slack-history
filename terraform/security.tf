# Critical / zero-day CVE alert job (BOT_MODE=security): runs hourly, same image
# as the daily bot, with its own task definition, state table and schedule.

# Dedupe state: one item per alerted CVE (+ a "cursor" item). TTL cleans up old CVEs.
resource "aws_dynamodb_table" "security_state" {
  name         = "${var.project_name}-security-state"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "pk"

  attribute {
    name = "pk"
    type = "S"
  }

  ttl {
    attribute_name = "ttl"
    enabled        = true
  }

  point_in_time_recovery {
    enabled = true
  }

  tags = {
    Name = "${var.project_name}-security-state"
  }
}

# Webhook for the secondary alert channel (#security-news). Optional: when unset,
# CRITICAL alerts are logged and never sent to the main channel.
resource "aws_ssm_parameter" "security_critical_webhook_url" {
  count       = var.security_critical_webhook_url != "" ? 1 : 0
  name        = "/${var.project_name}/security-critical-webhook-url"
  description = "Slack webhook URL for CRITICAL security alerts (#security-news)"
  type        = "SecureString"
  value       = var.security_critical_webhook_url
  tier        = "Standard"

  tags = {
    Name = "${var.project_name}-security-critical-webhook-url"
  }
}

# Task role permissions: only the state table.
resource "aws_iam_role_policy" "ecs_task_security_state" {
  name = "${var.project_name}-security-state"
  role = aws_iam_role.ecs_task_role.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = [
          "dynamodb:GetItem",
          "dynamodb:PutItem",
          "dynamodb:UpdateItem",
          "dynamodb:DeleteItem"
        ]
        Resource = [aws_dynamodb_table.security_state.arn]
      }
    ]
  })
}

resource "aws_ecs_task_definition" "security_alerts" {
  family                   = "${var.project_name}-security"
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = "256"
  memory                   = var.security_task_memory # MSRC monthly documents are ~25 MB of JSON
  execution_role_arn       = aws_iam_role.ecs_task_execution_role.arn
  task_role_arn            = aws_iam_role.ecs_task_role.arn

  container_definitions = jsonencode([
    {
      name      = "${var.project_name}-security"
      image     = "${aws_ecr_repository.slack_history_bot.repository_url}:latest"
      essential = true

      environment = [
        { name = "BOT_MODE", value = "security" },
        { name = "CLAUDE_MODEL", value = "claude-sonnet-5-5" },
        { name = "SECURITY_STATE_TABLE", value = aws_dynamodb_table.security_state.name },
        { name = "SECURITY_TRIAGE", value = "true" },
        { name = "SECURITY_USE_TENABLE", value = "true" },
        { name = "SECURITY_STALE_DAYS", value = "14" },
        { name = "TZ", value = "UTC" }
      ]

      secrets = concat(
        [
          { name = "SLACK_WEBHOOK_URL", valueFrom = aws_ssm_parameter.slack_webhook_url.arn },
          { name = "CLAUDE_API_KEY", valueFrom = aws_ssm_parameter.claude_api_key.arn }
        ],
        var.security_critical_webhook_url != "" ? [
          { name = "SECURITY_CRITICAL_WEBHOOK_URL", valueFrom = aws_ssm_parameter.security_critical_webhook_url[0].arn }
        ] : []
      )

      logConfiguration = {
        logDriver = "awslogs"
        options = {
          "awslogs-group"         = aws_cloudwatch_log_group.slack_history_bot.name
          "awslogs-region"        = var.aws_region
          "awslogs-stream-prefix" = "security"
        }
      }
    }
  ])

  tags = {
    Name = "${var.project_name}-security"
  }
}

resource "aws_scheduler_schedule" "security_alerts" {
  name       = "${var.project_name}-security"
  group_name = "default"

  flexible_time_window {
    mode = "OFF"
  }

  schedule_expression = var.security_schedule_expression
  description         = "Hourly critical/zero-day CVE check"
  state               = var.security_enabled ? "ENABLED" : "DISABLED"

  target {
    arn      = aws_ecs_cluster.main.arn
    role_arn = aws_iam_role.eventbridge_scheduler_role.arn

    ecs_parameters {
      task_definition_arn = aws_ecs_task_definition.security_alerts.arn
      launch_type         = "FARGATE"

      network_configuration {
        subnets          = data.aws_subnets.default.ids
        security_groups  = [aws_security_group.ecs_task.id]
        assign_public_ip = true
      }
    }

    # Retries are safe: alert state is claimed atomically in DynamoDB.
    retry_policy {
      maximum_event_age_in_seconds = 1800
      maximum_retry_attempts       = 1
    }
  }
}

# Alarm when the job fails (any ERROR exit logs "Security job failed").
resource "aws_cloudwatch_log_metric_filter" "security_failed" {
  name           = "${var.project_name}-security-failed"
  log_group_name = aws_cloudwatch_log_group.slack_history_bot.name
  pattern        = "\"Security job failed\""

  metric_transformation {
    name      = "SecurityJobFailed"
    namespace = var.project_name
    value     = "1"
  }
}

resource "aws_cloudwatch_metric_alarm" "security_failed" {
  alarm_name          = "${var.project_name}-security-failed"
  alarm_description   = "The critical-CVE alert job failed twice in a row (sources down or Slack rejecting posts)"
  namespace           = var.project_name
  metric_name         = "SecurityJobFailed"
  statistic           = "Sum"
  period              = 3600
  evaluation_periods  = 2
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
}
