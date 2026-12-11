variable "function_name" {
  type = string
}

variable "zip_path" {
  type = string
}

variable "table_name" {
  type = string
}

variable "table_arn" {
  type = string
}

variable "event_bus_name" {
  type = string
}

variable "event_bus_arn" {
  type = string
}

# null = unset. New accounts with a quota of 10 cannot reserve; set once the
# quota is raised.
variable "reserved_concurrency" {
  type    = number
  default = null
}

# Created before the function so Lambda never auto-creates an unbounded group.
resource "aws_cloudwatch_log_group" "sweeper" {
  name              = "/aws/lambda/${var.function_name}"
  retention_in_days = 7
}

data "aws_iam_policy_document" "assume" {
  statement {
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["lambda.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "sweeper" {
  name               = "${var.function_name}-role"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "sweeper" {
  statement {
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.sweeper.arn}:*"]
  }

  # Find stale outbox items on the sparse GSI1 index only.
  statement {
    actions   = ["dynamodb:Query"]
    resources = ["${var.table_arn}/index/GSI1"]
  }

  # GetItem: a staged case.resolved is held back until the case is resolved.
  statement {
    actions   = ["dynamodb:GetItem", "dynamodb:DeleteItem"]
    resources = [var.table_arn]
  }

  statement {
    actions   = ["events:PutEvents"]
    resources = [var.event_bus_arn]
  }
}

resource "aws_iam_role_policy" "sweeper" {
  name   = "sweeper"
  role   = aws_iam_role.sweeper.id
  policy = data.aws_iam_policy_document.sweeper.json
}

resource "aws_lambda_function" "sweeper" {
  function_name    = var.function_name
  role             = aws_iam_role.sweeper.arn
  filename         = var.zip_path
  source_code_hash = filebase64sha256(var.zip_path)
  runtime          = "provided.al2023"
  handler          = "bootstrap"
  architectures    = ["arm64"]
  memory_size      = 128
  timeout          = 30

  reserved_concurrent_executions = var.reserved_concurrency

  environment {
    variables = {
      CASES_TABLE    = var.table_name
      EVENT_BUS_NAME = var.event_bus_name
    }
  }

  depends_on = [aws_cloudwatch_log_group.sweeper, aws_iam_role_policy.sweeper]
}

# A schedule on the default bus (the rule is not an event pattern on cx-bus).
resource "aws_cloudwatch_event_rule" "sweeper" {
  name                = var.function_name
  description         = "Re-publish case events stuck in the outbox"
  schedule_expression = "rate(15 minutes)"
}

resource "aws_cloudwatch_event_target" "sweeper" {
  rule      = aws_cloudwatch_event_rule.sweeper.name
  target_id = "sweeper"
  arn       = aws_lambda_function.sweeper.arn
}

resource "aws_lambda_permission" "schedule" {
  statement_id  = "AllowEventBridgeSchedule"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.sweeper.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.sweeper.arn
}

output "function_name" {
  value = aws_lambda_function.sweeper.function_name
}
