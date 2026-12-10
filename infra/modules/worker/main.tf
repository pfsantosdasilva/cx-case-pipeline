variable "event_bus_name" {
  type = string
}

variable "event_bus_arn" {
  type = string
}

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

variable "queue_name" {
  type = string
}

variable "queue_arn" {
  type = string
}

variable "region" {
  type = string
}

variable "bedrock_model_id" {
  type = string
}

# null = unset. New accounts with a quota of 10 cannot reserve; set 2-5 once the
# quota is raised.
variable "reserved_concurrency" {
  type    = number
  default = null
}

# Created before the function so Lambda never auto-creates an unbounded group.
resource "aws_cloudwatch_log_group" "worker" {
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

resource "aws_iam_role" "worker" {
  name               = "${var.function_name}-role"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "worker" {
  statement {
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.worker.arn}:*"]
  }

  statement {
    actions = [
      "sqs:ReceiveMessage",
      "sqs:DeleteMessage",
      "sqs:GetQueueAttributes",
      "sqs:ChangeMessageVisibility",
    ]
    resources = [var.queue_arn]
  }

  statement {
    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
    ]
    resources = [var.table_arn]
  }

  # Announce case events on cx-bus (only this bus).
  statement {
    actions   = ["events:PutEvents"]
    resources = [var.event_bus_arn]
  }

  # Exactly one foundation model, no wildcard resource.
  statement {
    actions   = ["bedrock:InvokeModel"]
    resources = ["arn:aws:bedrock:${var.region}::foundation-model/${var.bedrock_model_id}"]
  }
}

resource "aws_iam_role_policy" "worker" {
  name   = "worker"
  role   = aws_iam_role.worker.id
  policy = data.aws_iam_policy_document.worker.json
}

# Queue visibility (180 s) is 6x the worker timeout (30 s), as AWS recommends,
# so a message is never redelivered while its first attempt is still running.
resource "aws_lambda_function" "worker" {
  function_name    = var.function_name
  role             = aws_iam_role.worker.arn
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
      CASES_TABLE      = var.table_name
      EVENT_BUS_NAME   = var.event_bus_name
      SQS_QUEUE_NAME   = var.queue_name
      LLM_PROVIDER     = "bedrock"
      BEDROCK_MODEL_ID = var.bedrock_model_id
    }
  }

  depends_on = [aws_cloudwatch_log_group.worker, aws_iam_role_policy.worker]
}

resource "aws_lambda_event_source_mapping" "queue" {
  event_source_arn        = var.queue_arn
  function_name           = aws_lambda_function.worker.arn
  batch_size              = 3
  function_response_types = ["ReportBatchItemFailures"]

  # 3 messages x 10 s classifier timeout can exceed the 30 s function timeout; the
  # worker stops starting messages near the deadline and reports them as failures.

  # Batching window 0: classify as soon as messages arrive.
  scaling_config {
    maximum_concurrency = 2
  }
}

output "function_name" {
  value = aws_lambda_function.worker.function_name
}
