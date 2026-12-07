variable "region" {
  type    = string
  default = "us-east-1"
}

variable "project" {
  type    = string
  default = "cx-case-pipeline"
}

# The repo uses GitHub's immutable OIDC subject (owner and repo IDs), so a
# renamed or re-created repo cannot take over these roles. The owner login is
# still part of it, so renaming the GitHub account needs a bootstrap apply. Check it with:
#   gh api repos/<owner>/<repo>/actions/oidc/customization/sub
variable "github_sub_prefix" {
  type    = string
  default = "repo:pfsantosdasilva@196186770/cx-case-pipeline@1479800298"
}

variable "create_oidc_provider" {
  type        = bool
  description = "True when the account has no GitHub OIDC provider yet (decided by make bootstrap-plan)."
  default     = false
}
