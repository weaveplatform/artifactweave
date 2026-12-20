data "artifactory_file" "fixture" {
  repository = "npm-local"
  path       = "fixture.txt"
}
