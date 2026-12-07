locals {
  # The download gate filters on this repository by key alone; a worker's
  # filter may name a repository that does not exist yet, so this reference
  # creates none.
  repository_key = "${var.resource_prefix}-generic"

  download_gate_sources = {
    1 = <<-EOT
      export default async (context: PlatformContext, data: BeforeDownloadRequest): Promise<BeforeDownloadResponse> => {
        return { status: 'DOWNLOAD_PROCEED', message: 'ok' };
      };
    EOT
    2 = <<-EOT
      export default async (context: PlatformContext, data: BeforeDownloadRequest): Promise<BeforeDownloadResponse> => {
        const path = data.metadata?.repoPath?.path ?? '';
        return { status: 'DOWNLOAD_PROCEED', message: `ok: $${path}` };
      };
    EOT
  }
}

# A gate before every download of a JAR from the repository. any_local is an
# explicit false and exclude_patterns an explicit empty set: the provider
# sends both and must read both back as sent, not as absent.
resource "platform_workers_service" "download_gate" {
  key         = "${var.resource_prefix}-download-gate"
  description = var.revision == 1 ? "Lets JAR downloads proceed" : "Lets JAR downloads proceed and names the path"
  enabled     = true
  action      = "BEFORE_DOWNLOAD"
  source_code = local.download_gate_sources[var.revision]

  filter_criteria = {
    artifact_filter_criteria = {
      repo_keys        = [local.repository_key]
      any_local        = false
      any_remote       = var.revision == 2 ? true : null
      include_patterns = ["**/*.jar"]
      exclude_patterns = []
    }
  }

  # Secret values are write-only: the server seals them and reads back only
  # their keys. Revision 2 drops gate_salt, which the provider sends as
  # markedForRemoval, and a new secret_value rotates gate_token.
  secrets = concat(
    [{ key = "gate_token", value = var.secret_value }],
    var.revision == 1 ? [{ key = "gate_salt", value = "${var.secret_value}-salt" }] : [],
  )
}

# A disabled nightly job. Revision 1 leaves the timezone out, so the
# provider's UTC default is what the server stores and returns.
resource "platform_workers_service" "nightly" {
  key         = "${var.resource_prefix}-nightly"
  description = "Nightly housekeeping, disabled until needed"
  enabled     = false
  action      = "SCHEDULED_EVENT"
  source_code = <<-EOT
    export default async (context: PlatformContext): Promise<{ message: string }> => {
      return { message: 'nightly run' };
    };
  EOT

  filter_criteria = {
    schedule = {
      cron     = "0 2 * * *"
      timezone = var.revision == 2 ? "Europe/London" : null
    }
  }
}

# AFTER_BUILD_INFO_SAVE takes no filter, so filter_criteria is left out and
# the server reads it back as an empty object.
resource "platform_workers_service" "build_audit" {
  key         = "${var.resource_prefix}-build-audit"
  description = "Records each saved build"
  enabled     = true
  action      = "AFTER_BUILD_INFO_SAVE"
  source_code = <<-EOT
    export default async (context: PlatformContext, data: AfterBuildInfoSaveRequest): Promise<{ message: string }> => {
      console.log(`build saved: $${data.build?.name ?? ''}`);
      return { message: 'recorded' };
    };
  EOT
}
