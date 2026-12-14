variable "region" {
  type    = string
  default = "us-east-1"
}

variable "project" {
  type    = string
  default = "cx-case-pipeline"
}

variable "alert_email" {
  type        = string
  description = "Email that receives budget alerts (from .env ALERT_EMAIL)."
}

variable "create_account_budget" {
  type        = bool
  default     = true
  description = "Create the account-wide budgets. True because this is the first project in the account; other projects set false so only one state owns them."
}

# Reserved concurrency per function (account quota is 1000). Each must be >= 1:
# 0 is the kill switch (make kill), never a Terraform value. worker and events
# must stay >= the SQS event source mapping maximum_concurrency (2), or SQS
# polling gets throttled. scripts/killswitch.sh (make revive) restores these
# same values: keep the defaults in step.
variable "reserved_concurrency" {
  type = object({
    api     = number
    worker  = number
    events  = number
    sweeper = number
  })
  default = {
    api     = 5
    worker  = 2
    events  = 2
    sweeper = 1
  }

  validation {
    condition     = alltrue([for v in values(var.reserved_concurrency) : v >= 1])
    error_message = "Every reserved concurrency must be >= 1 (0 is the kill switch, not a Terraform value)."
  }
}

variable "bedrock_model_id" {
  type        = string
  default     = "amazon.nova-micro-v1:0"
  description = "Bedrock foundation model the worker may invoke (exact ARN in its IAM policy)."
}

variable "domain_name" {
  description = "Public hostname served through Cloudflare (DNS lives in Cloudflare, not Route 53)."
  type        = string
  default     = "cases.paulofsantos.com"
}

variable "create_event_bus" {
  type        = bool
  default     = true
  description = "Create the shared cx-bus event bus. Set false when another CX project in the account already owns it; it is then looked up."
}

variable "event_bus_name" {
  type    = string
  default = "cx-bus"
}
