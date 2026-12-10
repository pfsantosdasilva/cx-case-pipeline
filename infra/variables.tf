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

# New accounts with a Lambda quota of 10 cannot reserve concurrency: leave null
# until the quota is raised, then set 2-5.
variable "reserved_concurrency" {
  type    = number
  default = null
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
