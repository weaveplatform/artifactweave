resource "artifactory_local_npm_repository" "npm" {
  key = "npm-local"
}

resource "null_resource" "marker" {}

module "files" {
  source = "./modules/files"
}

output "key" {
  value = artifactory_local_npm_repository.npm.key
}
