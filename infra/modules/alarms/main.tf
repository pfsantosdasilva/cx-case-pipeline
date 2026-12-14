variable "project" {
  type = string
}

variable "alert_email" {
  type = string
}

variable "dlq_names" {
  type        = list(string)
  description = "Dead-letter queues that must stay empty."
}

variable "sweeper_function_name" {
  type = string
}

data "aws_caller_identity" "current" {}

# No KMS key on purpose: CloudWatch alarms cannot publish to a topic encrypted
# with the AWS-managed SNS key, and a customer-managed key costs US$ 1/month.
# The messages only carry alarm names and metric values.
#trivy:ignore:AVD-AWS-0095
#tfsec:ignore:aws-sns-enable-topic-encryption
resource "aws_sns_topic" "alerts" {
  name = "${var.project}-alerts"
}

resource "aws_sns_topic_subscription" "email" {
  topic_arn = aws_sns_topic.alerts.arn
  protocol  = "email"
  endpoint  = var.alert_email
}

data "aws_iam_policy_document" "alerts" {
  statement {
    sid       = "CloudWatchAlarmsPublish"
    actions   = ["sns:Publish"]
    resources = [aws_sns_topic.alerts.arn]

    principals {
      type        = "Service"
      identifiers = ["cloudwatch.amazonaws.com"]
    }

    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [data.aws_caller_identity.current.account_id]
    }
  }
}

resource "aws_sns_topic_policy" "alerts" {
  arn    = aws_sns_topic.alerts.arn
  policy = data.aws_iam_policy_document.alerts.json
}

# Anything visible in a DLQ failed three deliveries and needs a human.
resource "aws_cloudwatch_metric_alarm" "dlq" {
  for_each = toset(var.dlq_names)

  alarm_name          = "${each.value}-not-empty" # DLQ names already carry the project prefix
  alarm_description   = "Messages are waiting in ${each.value}"
  namespace           = "AWS/SQS"
  metric_name         = "ApproximateNumberOfMessagesVisible"
  dimensions          = { QueueName = each.value }
  statistic           = "Maximum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

# The sweeper runs every 15 minutes: two failing runs in a row.
resource "aws_cloudwatch_metric_alarm" "sweeper_errors" {
  alarm_name          = "${var.project}-sweeper-errors"
  alarm_description   = "The outbox sweeper failed two runs in a row"
  namespace           = "AWS/Lambda"
  metric_name         = "Errors"
  dimensions          = { FunctionName = var.sweeper_function_name }
  statistic           = "Sum"
  period              = 900
  evaluation_periods  = 2
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}
