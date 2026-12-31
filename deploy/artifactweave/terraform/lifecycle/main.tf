locals {
  # The resources and the fixture output both read these, so what is applied
  # and what is checked cannot drift apart.
  names = {
    global  = var.global_stage_name
    project = "${var.project_key}-UAT"
    spare   = var.spare_stage_name
  }
  categories = {
    # The provider's default, which the global and the project's stage leave
    # it to send.
    default = "promote"
    spare   = var.revision == 1 ? "none" : "promote"
  }

  # The names come from the stage resources, not from local.names, so Terraform
  # changes a stage before the lifecycle that lists it. In revision 2 that
  # makes the spare stage a promote stage first; the server refuses a stage of
  # category none in a lifecycle.
  promote_stages = {
    "1" = ["DEV", platform_lifecycle_stage.global.name, platform_lifecycle_stage.project.name]
    "2" = ["DEV", platform_lifecycle_stage.project.name, platform_lifecycle_stage.spare.name]
    "3" = ["DEV"]
  }[tostring(var.revision)]
}

resource "project" "lifecycle" {
  key          = var.project_key
  display_name = "Lifecycle reference"
  description  = "Owns a stage and the order in which its releases are promoted"

  admin_privileges {
    manage_members           = true
    manage_resources         = true
    manage_remote_repository = false
    index_resources          = false
  }
}

# Any project's lifecycle can list a stage without a project key.
resource "platform_lifecycle_stage" "global" {
  name = local.names.global
}

# The key comes from the project resource, so the project is created before its
# stage and its lifecycle and destroyed after them.
resource "platform_lifecycle_stage" "project" {
  name        = local.names.project
  project_key = project.lifecycle.key
}

resource "platform_lifecycle_stage" "spare" {
  name     = local.names.spare
  category = local.categories.spare
}

# PROD is always the release stage and is not listed.
resource "platform_lifecycle" "project" {
  project_key    = project.lifecycle.key
  promote_stages = local.promote_stages
}
