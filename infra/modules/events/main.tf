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

# The queue the function feeds (cases to classify).
variable "cases_queue_name" {
  type = string
}

variable "cases_queue_arn" {
  type = string
}

# The queue it consumes (cx-bus events).
variable "events_queue_arn" {
  type = string
}

# null = unset. New accounts with a quota of 10 cannot reserve; set 2-5 once the
# quota is raised.
variable "reserved_concurrency" {
  type    = number
  default = null
}

# Created before the function so Lambda never auto-creates an unbounded group.
resource "aws_cloudwatch_log_group" "events" {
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

resource "aws_iam_role" "events" {
  name               = "${var.function_name}-role"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "events" {
  statement {
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.events.arn}:*"]
  }

  statement {
    actions   = ["sqs:ReceiveMessage", "sqs:DeleteMessage", "sqs:GetQueueAttributes", "sqs:ChangeMessageVisibility"]
    resources = [var.events_queue_arn]
  }

  statement {
    actions   = ["sqs:SendMessage", "sqs:GetQueueUrl"]
    resources = [var.cases_queue_arn]
  }

  statement {
    actions   = ["dynamodb:GetItem", "dynamodb:PutItem"]
    resources = [var.table_arn]
  }
}

resource "aws_iam_role_policy" "events" {
  name   = "events"
  role   = aws_iam_role.events.id
  policy = data.aws_iam_policy_document.events.json
}

# Queue visibility (60 s) is 6x the timeout (10 s). A batch of 2 events with a
# 3 s budget each fits inside the timeout.
resource "aws_lambda_function" "events" {
  function_name    = var.function_name
  role             = aws_iam_role.events.arn
  filename         = var.zip_path
  source_code_hash = filebase64sha256(var.zip_path)
  runtime          = "provided.al2023"
  handler          = "bootstrap"
  architectures    = ["arm64"]
  memory_size      = 128
  timeout          = 10

  reserved_concurrent_executions = var.reserved_concurrency

  environment {
    variables = {
      CASES_TABLE    = var.table_name
      SQS_QUEUE_NAME = var.cases_queue_name
    }
  }

  depends_on = [aws_cloudwatch_log_group.events, aws_iam_role_policy.events]
}

resource "aws_lambda_event_source_mapping" "queue" {
  event_source_arn        = var.events_queue_arn
  function_name           = aws_lambda_function.events.arn
  batch_size              = 2
  function_response_types = ["ReportBatchItemFailures"]

  scaling_config {
    maximum_concurrency = 2
  }
}

output "function_name" {
  value = aws_lambda_function.events.function_name
}
