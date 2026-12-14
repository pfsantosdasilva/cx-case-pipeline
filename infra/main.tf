provider "aws" {
  region = var.region

  default_tags {
    tags = {
      project    = var.project
      managed_by = "terraform"
    }
  }
}

data "aws_caller_identity" "current" {}

locals {
  # The secret itself is created outside Terraform (make webhook-secret) so its
  # value never lands in state. Only its name and ARN are used here.
  webhook_secret_param = "/${var.project}/webhook-secret"
  webhook_secret_arn   = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter${local.webhook_secret_param}"
  # Shared secret Cloudflare sends as X-Origin-Auth (make origin-secret).
  origin_auth_param = "/${var.project}/origin-auth"
  origin_auth_arn   = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter${local.origin_auth_param}"
  # Agent login: PBKDF2 hash and session HMAC key (make agent-password).
  agent_password_hash_param = "/${var.project}/agent-password-hash"
  agent_password_hash_arn   = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter${local.agent_password_hash_param}"
  session_key_param         = "/${var.project}/session-key"
  session_key_arn           = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter${local.session_key_param}"
}

module "table" {
  source = "./modules/table"
  name   = "${var.project}-cases"
}

module "queue" {
  source = "./modules/queue"
  name   = "${var.project}-cases"
}

module "api" {
  source               = "./modules/api"
  event_bus_name       = local.event_bus_name
  event_bus_arn        = local.event_bus_arn
  function_name        = "${var.project}-api"
  zip_path             = "${path.root}/../dist/api.zip"
  table_name           = module.table.name
  table_arn            = module.table.arn
  queue_name           = module.queue.name
  queue_arn            = module.queue.arn
  webhook_secret_param = local.webhook_secret_param
  webhook_secret_arn   = local.webhook_secret_arn
  origin_auth_param    = local.origin_auth_param
  origin_auth_arn      = local.origin_auth_arn

  agent_password_hash_param = local.agent_password_hash_param
  agent_password_hash_arn   = local.agent_password_hash_arn
  session_key_param         = local.session_key_param
  session_key_arn           = local.session_key_arn
  reserved_concurrency      = var.reserved_concurrency.api
}

module "worker" {
  source               = "./modules/worker"
  event_bus_name       = local.event_bus_name
  event_bus_arn        = local.event_bus_arn
  function_name        = "${var.project}-worker"
  zip_path             = "${path.root}/../dist/worker.zip"
  table_name           = module.table.name
  table_arn            = module.table.arn
  queue_name           = module.queue.name
  queue_arn            = module.queue.arn
  reserved_concurrency = var.reserved_concurrency.worker
  region               = var.region
  bedrock_model_id     = var.bedrock_model_id
}

# Inbound events from the CX platform: bus rule -> SQS queue (+DLQ) -> events
# Lambda. Short DLQ retention: an event that failed three times is stale.
module "events_queue" {
  source                     = "./modules/queue"
  name                       = "${var.project}-events"
  visibility_timeout_seconds = 60 # 6x the events Lambda timeout (10 s)
  dlq_retention_seconds      = 86400
}

module "events" {
  source               = "./modules/events"
  function_name        = "${var.project}-events"
  zip_path             = "${path.root}/../dist/events.zip"
  table_name           = module.table.name
  table_arn            = module.table.arn
  cases_queue_name     = module.queue.name
  cases_queue_arn      = module.queue.arn
  events_queue_arn     = module.events_queue.arn
  reserved_concurrency = var.reserved_concurrency.events
}

# Re-publishes case events stuck in the outbox (scheduled every 15 minutes).
module "sweeper" {
  source               = "./modules/sweeper"
  function_name        = "${var.project}-sweeper"
  zip_path             = "${path.root}/../dist/sweeper.zip"
  table_name           = module.table.name
  table_arn            = module.table.arn
  event_bus_name       = local.event_bus_name
  event_bus_arn        = local.event_bus_arn
  reserved_concurrency = var.reserved_concurrency.sweeper
}

# The bus is shared by the CX services: created only when this stack is told to.
resource "aws_cloudwatch_event_bus" "cx" {
  count = var.create_event_bus ? 1 : 0
  name  = var.event_bus_name
}

data "aws_cloudwatch_event_bus" "cx" {
  count = var.create_event_bus ? 0 : 1
  name  = var.event_bus_name
}

locals {
  event_bus_name = var.create_event_bus ? aws_cloudwatch_event_bus.cx[0].name : data.aws_cloudwatch_event_bus.cx[0].name
  event_bus_arn  = var.create_event_bus ? aws_cloudwatch_event_bus.cx[0].arn : data.aws_cloudwatch_event_bus.cx[0].arn
}

resource "aws_cloudwatch_event_rule" "inbound" {
  name           = "${var.project}-inbound"
  description    = "incident.detected and handoff.requested from the CX platform"
  event_bus_name = local.event_bus_name

  event_pattern = jsonencode({
    "$or" = [
      { source = ["cx.incident-service"], "detail-type" = ["incident.detected"] },
      { source = ["cx.chat-handoff"], "detail-type" = ["handoff.requested"] },
    ]
  })
}

resource "aws_cloudwatch_event_target" "inbound" {
  rule           = aws_cloudwatch_event_rule.inbound.name
  event_bus_name = local.event_bus_name
  target_id      = "events-queue"
  arn            = module.events_queue.arn
}

# Only this rule may send to the queue.
data "aws_iam_policy_document" "events_queue" {
  statement {
    actions   = ["sqs:SendMessage"]
    resources = [module.events_queue.arn]

    principals {
      type        = "Service"
      identifiers = ["events.amazonaws.com"]
    }

    condition {
      test     = "ArnEquals"
      variable = "aws:SourceArn"
      values   = [aws_cloudwatch_event_rule.inbound.arn]
    }
  }
}

resource "aws_sqs_queue_policy" "events" {
  queue_url = module.events_queue.url
  policy    = data.aws_iam_policy_document.events_queue.json
}

# Email alerts: a dead-letter queue has messages, or the sweeper keeps failing.
module "alarms" {
  source                = "./modules/alarms"
  project               = var.project
  alert_email           = var.alert_email
  dlq_names             = [module.queue.dlq_name, module.events_queue.dlq_name]
  sweeper_function_name = module.sweeper.function_name
}

module "budget" {
  source                = "./modules/budget"
  project               = var.project
  alert_email           = var.alert_email
  create_account_budget = var.create_account_budget
}

# Certificate for the custom domain. DNS is in Cloudflare, so validation is
# manual: the owner adds the CNAME from `make outputs`. There is deliberately
# no aws_acm_certificate_validation, so a deploy never waits on DNS.
resource "aws_acm_certificate" "domain" {
  domain_name       = var.domain_name
  validation_method = "DNS"

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_apigatewayv2_domain_name" "domain" {
  domain_name = var.domain_name

  domain_name_configuration {
    certificate_arn = aws_acm_certificate.domain.arn
    endpoint_type   = "REGIONAL"
    security_policy = "TLS_1_2"
  }
}

resource "aws_apigatewayv2_api_mapping" "domain" {
  api_id      = module.api.api_id
  domain_name = aws_apigatewayv2_domain_name.domain.id
  stage       = module.api.stage_id
}
