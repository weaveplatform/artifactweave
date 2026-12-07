output "fixture" {
  value = {
    worker_keys = {
      download_gate = platform_workers_service.download_gate.key
      nightly       = platform_workers_service.nightly.key
      build_audit   = platform_workers_service.build_audit.key
    }
    repository_key = local.repository_key
  }
  description = "The worker keys and the repository key the download gate filters on; nothing sensitive."
}
