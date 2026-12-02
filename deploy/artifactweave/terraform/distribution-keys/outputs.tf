output "key_ids" {
  value = {
    (artifactory_distribution_public_key.plain.alias)    = artifactory_distribution_public_key.plain.key_id
    (artifactory_distribution_public_key.indented.alias) = artifactory_distribution_public_key.indented.key_id
  }
  description = "The server-assigned kid of each trusted key, by alias."
}
output "fingerprints" {
  value = {
    (artifactory_distribution_public_key.plain.alias)    = artifactory_distribution_public_key.plain.fingerprint
    (artifactory_distribution_public_key.indented.alias) = artifactory_distribution_public_key.indented.fingerprint
  }
  description = "The fingerprint the server read from each trusted key, by alias."
}
