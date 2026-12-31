output "fixture" {
  description = "The stages and the project's lifecycle of the applied revision, which tools/lifecycleproof compares with the server."
  value = {
    revision    = var.revision
    project_key = var.project_key
    stages = {
      global  = { name = local.names.global, category = local.categories.default, project_key = null }
      project = { name = local.names.project, category = local.categories.default, project_key = var.project_key }
      spare   = { name = local.names.spare, category = local.categories.spare, project_key = null }
    }
    promote_stages = local.promote_stages
  }
}
