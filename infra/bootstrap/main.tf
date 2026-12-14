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
  account_id   = data.aws_caller_identity.current.account_id
  state_bucket = "paulofsantos-tfstate-${local.account_id}"
  name_pattern = "${var.project}*"
  arn_prefix   = "arn:aws:%s:${var.region}:${local.account_id}"
  oidc_arn     = var.create_oidc_provider ? aws_iam_openid_connect_provider.github[0].arn : data.aws_iam_openid_connect_provider.github[0].arn
}

# The provider is shared by every project in the account: use it if it exists.
resource "aws_iam_openid_connect_provider" "github" {
  count          = var.create_oidc_provider ? 1 : 0
  url            = "https://token.actions.githubusercontent.com"
  client_id_list = ["sts.amazonaws.com"]
}

data "aws_iam_openid_connect_provider" "github" {
  count = var.create_oidc_provider ? 0 : 1
  url   = "https://token.actions.githubusercontent.com"
}

data "aws_iam_policy_document" "deploy_trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [local.oidc_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = ["${var.github_sub_prefix}:environment:prod"]
    }
  }
}

data "aws_iam_policy_document" "plan_trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [local.oidc_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = ["${var.github_sub_prefix}:pull_request"]
    }
  }
}

data "aws_iam_policy_document" "deploy" {
  statement {
    sid       = "Lambda"
    actions   = ["lambda:*"]
    resources = [format("${local.arn_prefix}:function:%s", "lambda", local.name_pattern)]
  }

  # Event source mappings have their own ARN (a random UUID), not the function name.
  statement {
    sid = "LambdaEventSourceMappings"
    actions = [
      "lambda:CreateEventSourceMapping", "lambda:UpdateEventSourceMapping", "lambda:DeleteEventSourceMapping",
      "lambda:GetEventSourceMapping", "lambda:TagResource", "lambda:UntagResource",
      "lambda:ListTags",
    ]
    resources = [format("${local.arn_prefix}:event-source-mapping:*", "lambda")]
  }

  # The shared cx-bus bus and this project's rules on it. The plan role reads
  # them through the ReadOnlyAccess managed policy.
  statement {
    sid = "EventBridge"
    actions = [
      "events:CreateEventBus", "events:DeleteEventBus", "events:DescribeEventBus",
      "events:PutRule", "events:DeleteRule", "events:DescribeRule",
      "events:PutTargets", "events:RemoveTargets", "events:ListTargetsByRule",
      "events:TagResource", "events:UntagResource", "events:ListTagsForResource",
    ]
    resources = [
      format("${local.arn_prefix}:event-bus/cx-bus", "events"),
      format("${local.arn_prefix}:rule/cx-bus/%s", "events", local.name_pattern),
      # Schedule rules of this project live on the default bus (rule/<name>).
      format("${local.arn_prefix}:rule/%s", "events", local.name_pattern),
    ]
  }

  statement {
    sid = "LogGroups"
    actions = [
      "logs:CreateLogGroup", "logs:DeleteLogGroup", "logs:PutRetentionPolicy", "logs:DeleteRetentionPolicy",
      "logs:TagResource", "logs:UntagResource", "logs:ListTagsForResource", "logs:ListTagsLogGroup",
      "logs:TagLogGroup", "logs:UntagLogGroup",
    ]
    resources = [
      format("${local.arn_prefix}:log-group:/aws/lambda/%s", "logs", local.name_pattern),
      format("${local.arn_prefix}:log-group:/aws/lambda/%s:*", "logs", local.name_pattern),
    ]
  }

  statement {
    sid       = "LogGroupsDescribe"
    actions   = ["logs:DescribeLogGroups"]
    resources = ["*"] # AWS does not support resource-level scoping for DescribeLogGroups.
  }

  statement {
    sid       = "Sqs"
    actions   = ["sqs:*"]
    resources = [format("${local.arn_prefix}:%s", "sqs", local.name_pattern)]
  }

  statement {
    sid       = "DynamoDb"
    actions   = ["dynamodb:*"]
    resources = [format("${local.arn_prefix}:table/%s", "dynamodb", local.name_pattern)]
  }

  statement {
    sid       = "DynamoDbDescribeLimits"
    actions   = ["dynamodb:DescribeLimits"]
    resources = ["*"] # Account-level call, no resource type.
  }

  statement {
    sid = "ApiGatewayV2"
    actions = [
      "apigateway:GET", "apigateway:POST", "apigateway:PUT", "apigateway:PATCH", "apigateway:DELETE",
      "apigateway:TagResource", "apigateway:UntagResource",
    ]
    # API IDs are generated, so the APIs cannot be matched by name. The role is
    # still limited to API Gateway in this account and region.
    resources = [
      "arn:aws:apigateway:${var.region}::/apis",
      "arn:aws:apigateway:${var.region}::/apis/*",
      "arn:aws:apigateway:${var.region}::/tags/*",
      "arn:aws:apigateway:${var.region}::/domainnames",
      "arn:aws:apigateway:${var.region}::/domainnames/*", # includes API mappings
    ]
  }

  statement {
    sid = "AcmCertificates"
    actions = [
      "acm:DescribeCertificate", "acm:DeleteCertificate", "acm:ListTagsForCertificate",
      "acm:AddTagsToCertificate", "acm:RemoveTagsFromCertificate",
    ]
    resources = [format("${local.arn_prefix}:certificate/*", "acm")]
  }

  statement {
    sid       = "AcmRequestCertificate"
    actions   = ["acm:RequestCertificate"]
    resources = ["*"] # RequestCertificate does not support resource-level permissions.

    # ...so restrict it by condition: only our own domain, only DNS validation.
    condition {
      test     = "ForAllValues:StringLike"
      variable = "acm:DomainNames"
      values   = ["*.paulofsantos.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "acm:ValidationMethod"
      values   = ["DNS"]
    }
  }

  statement {
    sid = "CloudWatchAlarms"
    actions = [
      "cloudwatch:PutMetricAlarm", "cloudwatch:DeleteAlarms", "cloudwatch:ListTagsForResource",
      "cloudwatch:TagResource", "cloudwatch:UntagResource",
    ]
    resources = [format("${local.arn_prefix}:alarm:%s", "cloudwatch", local.name_pattern)]
  }

  # DescribeAlarms does not support resource-level permissions.
  statement {
    sid       = "CloudWatchAlarmsDescribe"
    actions   = ["cloudwatch:DescribeAlarms"]
    resources = ["*"]
  }

  statement {
    sid = "SnsAlertTopic"
    actions = [
      "sns:CreateTopic", "sns:DeleteTopic", "sns:GetTopicAttributes", "sns:SetTopicAttributes",
      "sns:Subscribe", "sns:Unsubscribe", "sns:GetSubscriptionAttributes", "sns:SetSubscriptionAttributes",
      "sns:ListSubscriptionsByTopic", "sns:TagResource", "sns:UntagResource", "sns:ListTagsForResource",
    ]
    resources = [format("${local.arn_prefix}:%s", "sns", local.name_pattern)]
  }

  statement {
    sid = "Budgets"
    actions = [
      "budgets:ViewBudget", "budgets:ModifyBudget", "budgets:ListTagsForResource",
      "budgets:TagResource", "budgets:UntagResource",
    ]
    resources = [
      "arn:aws:budgets::${local.account_id}:budget/${var.project}-*",
      "arn:aws:budgets::${local.account_id}:budget/account-monthly-*",
    ]
  }

  # Role names end in -role (<function>-role); the deploy and plan roles do
  # not, so they stay out of reach of their own pipeline.
  statement {
    sid = "IamProjectRoles"
    actions = [
      "iam:CreateRole", "iam:DeleteRole", "iam:GetRole", "iam:UpdateRole", "iam:UpdateAssumeRolePolicy",
      "iam:TagRole", "iam:UntagRole", "iam:ListRoleTags",
      "iam:PutRolePolicy", "iam:DeleteRolePolicy", "iam:GetRolePolicy",
      "iam:ListRolePolicies", "iam:ListAttachedRolePolicies", "iam:ListInstanceProfilesForRole",
    ]
    resources = ["arn:aws:iam::${local.account_id}:role/${var.project}-*-role"]
  }

  statement {
    sid       = "IamPassRole"
    actions   = ["iam:PassRole"]
    resources = ["arn:aws:iam::${local.account_id}:role/${var.project}-*-role"]
    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["lambda.amazonaws.com"]
    }
  }

  statement {
    sid       = "StateBucketList"
    actions   = ["s3:ListBucket", "s3:GetBucketLocation"]
    resources = ["arn:aws:s3:::${local.state_bucket}"]
  }

  statement {
    sid       = "StateObjects"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = ["arn:aws:s3:::${local.state_bucket}/${var.project}/*"]
  }

  statement {
    sid       = "ReadSecrets"
    actions   = ["ssm:GetParameter"]
    resources = [format("${local.arn_prefix}:parameter/%s/*", "ssm", var.project)]
  }

  statement {
    sid       = "Identity"
    actions   = ["sts:GetCallerIdentity"]
    resources = ["*"] # Takes no resource.
  }

  # Explicit deny wins over any wildcard above: the pipeline cannot rewrite the
  # bootstrap state, its own roles or the OIDC provider.
  statement {
    sid       = "ProtectBootstrap"
    effect    = "Deny"
    actions   = ["s3:PutObject", "s3:DeleteObject"]
    resources = ["arn:aws:s3:::${local.state_bucket}/${var.project}/bootstrap.tfstate*"]
  }

  statement {
    sid       = "ProtectOwnRoles"
    effect    = "Deny"
    actions   = ["iam:*"]
    resources = [aws_iam_role.deploy.arn, aws_iam_role.plan.arn, local.oidc_arn]
  }
}

resource "aws_iam_role" "deploy" {
  name                 = "${var.project}-deploy"
  assume_role_policy   = data.aws_iam_policy_document.deploy_trust.json
  max_session_duration = 3600
}

resource "aws_iam_role_policy" "deploy" {
  name   = "deploy"
  role   = aws_iam_role.deploy.id
  policy = data.aws_iam_policy_document.deploy.json
}

data "aws_iam_policy_document" "plan_state" {
  statement {
    sid       = "StateRead"
    actions   = ["s3:GetObject"]
    resources = ["arn:aws:s3:::${local.state_bucket}/${var.project}/*"]
  }
  statement {
    sid       = "StateList"
    actions   = ["s3:ListBucket"]
    resources = ["arn:aws:s3:::${local.state_bucket}"]
  }
}

# ReadOnlyAccess can read SecureStrings; PR workflows must not.
data "aws_iam_policy_document" "plan_deny_secrets" {
  statement {
    sid     = "DenyProjectSecrets"
    effect  = "Deny"
    actions = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath", "ssm:GetParameterHistory"]
    # GetParametersByPath is authorized on the path itself, without the trailing /*.
    resources = [
      format("${local.arn_prefix}:parameter/%s", "ssm", var.project),
      format("${local.arn_prefix}:parameter/%s/*", "ssm", var.project),
    ]
  }
}

resource "aws_iam_role_policy" "plan_deny_secrets" {
  name   = "deny-secrets"
  role   = aws_iam_role.plan.id
  policy = data.aws_iam_policy_document.plan_deny_secrets.json
}

# PR plans run with -lock=false, so this role needs no write access at all.
resource "aws_iam_role" "plan" {
  name                 = "${var.project}-plan"
  assume_role_policy   = data.aws_iam_policy_document.plan_trust.json
  max_session_duration = 3600
}

resource "aws_iam_role_policy_attachment" "plan_readonly" {
  role       = aws_iam_role.plan.name
  policy_arn = "arn:aws:iam::aws:policy/ReadOnlyAccess"
}

resource "aws_iam_role_policy" "plan_state" {
  name   = "state-read"
  role   = aws_iam_role.plan.id
  policy = data.aws_iam_policy_document.plan_state.json
}
