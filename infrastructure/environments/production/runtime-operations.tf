variable "ai_runtime_operator_user_ids" {
  description = "Explicit Livento user IDs allowed to manage global AI resources. Empty disables access; tenant roles do not grant access."
  type        = set(string)
  default     = []

  validation {
    condition     = alltrue([for id in var.ai_runtime_operator_user_ids : length(trimspace(id)) > 0 && !strcontains(id, ",")])
    error_message = "Operator IDs must be nonempty and cannot contain commas."
  }
}
