resource "artifactory_archive_policy" "packages" {
  key                 = var.policy_key
  description         = "Archive older fixture Maven packages"
  cron_expression     = "0 0 2 1 1 ? 2099"
  duration_in_minutes = 17
  enabled             = true
  skip_trashcan       = false

  search_criteria = {
    package_types          = ["maven"]
    repos                  = [var.repository_key]
    included_packages      = ["org.example:archive-*"]
    excluded_packages      = ["org.example:archive-keep"]
    include_all_projects   = false
    included_projects      = ["default"]
    created_before_in_days = 37
    included_properties    = { "archive.fixture" = ["eligible"] }
  }
}
