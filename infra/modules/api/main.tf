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

variable "webhook_secret_param" {
  type = string
}

variable "webhook_secret_arn" {
  type = string
}

variable "origin_auth_param" {
  type = string
}

variable "origin_auth_arn" {
  type = string
}

variable "agent_password_hash_param" {
  type = string
}

variable "agent_password_hash_arn" {
  type = string
}

variable "session_key_param" {
  type = string
}

variable "session_key_arn" {
  type = string
}

# Reserved concurrency (>= 1); null leaves the function unreserved.
variable "reserved_concurrency" {
  type    = number
  default = null
}

# Per-route throttles (requests per second, burst) for the two public write
# paths. Everything else uses the 10/20 stage default.
variable "cases_throttle_rate" {
  type    = number
  default = 1
}

variable "cases_throttle_burst" {
  type    = number
  default = 5
}

variable "login_throttle_rate" {
  type    = number
  default = 1
}

variable "login_throttle_burst" {
  type    = number
  default = 3
}

# Created before the function so Lambda never auto-creates an unbounded group.
resource "aws_cloudwatch_log_group" "api" {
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

resource "aws_iam_role" "api" {
  name               = "${var.function_name}-role"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "api" {
  statement {
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.api.arn}:*"]
  }

  statement {
    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
      "dynamodb:DescribeTable",
    ]
    resources = [var.table_arn, "${var.table_arn}/index/GSI1"] # case list queries GSI1
  }

  # Announce case events on cx-bus (only this bus).
  statement {
    actions   = ["events:PutEvents"]
    resources = [var.event_bus_arn]
  }

  statement {
    actions   = ["sqs:SendMessage", "sqs:GetQueueUrl", "sqs:GetQueueAttributes"]
    resources = [var.queue_arn]
  }

  statement {
    actions   = ["ssm:GetParameter"]
    resources = [var.webhook_secret_arn, var.origin_auth_arn, var.agent_password_hash_arn, var.session_key_arn]
  }
}

resource "aws_iam_role_policy" "api" {
  name   = "api"
  role   = aws_iam_role.api.id
  policy = data.aws_iam_policy_document.api.json
}

resource "aws_lambda_function" "api" {
  function_name = var.function_name
  role          = aws_iam_role.api.arn
  filename      = var.zip_path
  # Hash of the zip: a new build publishes a new version.
  source_code_hash = filebase64sha256(var.zip_path)
  runtime          = "provided.al2023"
  handler          = "bootstrap"
  architectures    = ["arm64"]
  memory_size      = 128
  timeout          = 10
  publish          = true

  reserved_concurrent_executions = var.reserved_concurrency

  environment {
    variables = {
      CASES_TABLE          = var.table_name
      EVENT_BUS_NAME       = var.event_bus_name
      SQS_QUEUE_NAME       = var.queue_name
      WEBHOOK_SECRET_PARAM = var.webhook_secret_param
      ORIGIN_AUTH_PARAM    = var.origin_auth_param

      AGENT_PASSWORD_HASH_PARAM = var.agent_password_hash_param
      SESSION_KEY_PARAM         = var.session_key_param
    }
  }

  depends_on = [aws_cloudwatch_log_group.api, aws_iam_role_policy.api]
}

resource "aws_lambda_alias" "live" {
  name             = "live"
  function_name    = aws_lambda_function.api.function_name
  function_version = aws_lambda_function.api.version
}

resource "aws_apigatewayv2_api" "this" {
  name                         = var.function_name
  protocol_type                = "HTTP"
  disable_execute_api_endpoint = true
}

resource "aws_apigatewayv2_integration" "lambda" {
  api_id                 = aws_apigatewayv2_api.this.id
  integration_type       = "AWS_PROXY"
  integration_uri        = aws_lambda_alias.live.invoke_arn
  payload_format_version = "2.0"
}

resource "aws_apigatewayv2_route" "default" {
  api_id    = aws_apigatewayv2_api.this.id
  route_key = "$default"
  target    = "integrations/${aws_apigatewayv2_integration.lambda.id}"
}

# Explicit routes exist only so they can carry their own throttle. The key must
# equal the path the app serves; the Lambda adapter routes on rawPath.
resource "aws_apigatewayv2_route" "post_cases" {
  api_id    = aws_apigatewayv2_api.this.id
  route_key = "POST /v1/cases"
  target    = "integrations/${aws_apigatewayv2_integration.lambda.id}"
}

resource "aws_apigatewayv2_route" "post_login" {
  api_id    = aws_apigatewayv2_api.this.id
  route_key = "POST /agent/login"
  target    = "integrations/${aws_apigatewayv2_integration.lambda.id}"
}

resource "aws_apigatewayv2_stage" "default" {
  api_id      = aws_apigatewayv2_api.this.id
  name        = "$default"
  auto_deploy = true

  default_route_settings {
    throttling_rate_limit  = 10
    throttling_burst_limit = 20
  }

  route_settings {
    route_key              = aws_apigatewayv2_route.post_cases.route_key
    throttling_rate_limit  = var.cases_throttle_rate
    throttling_burst_limit = var.cases_throttle_burst
  }

  route_settings {
    route_key              = aws_apigatewayv2_route.post_login.route_key
    throttling_rate_limit  = var.login_throttle_rate
    throttling_burst_limit = var.login_throttle_burst
  }
}

resource "aws_lambda_permission" "apigw" {
  statement_id  = "AllowHttpApiInvoke"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.api.function_name
  qualifier     = aws_lambda_alias.live.name
  principal     = "apigateway.amazonaws.com"
  source_arn    = "${aws_apigatewayv2_api.this.execution_arn}/*/*"
}

output "api_id" {
  value = aws_apigatewayv2_api.this.id
}

output "function_name" {
  value = aws_lambda_function.api.function_name
}

output "execution_arn" {
  value = aws_apigatewayv2_api.this.execution_arn
}

output "stage_id" {
  value = aws_apigatewayv2_stage.default.id
}
