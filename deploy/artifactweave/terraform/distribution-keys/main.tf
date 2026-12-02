# Public keys this instance trusts for verifying release bundle signatures.
resource "artifactory_distribution_public_key" "plain" {
  alias      = "${var.alias_prefix}-plain"
  public_key = var.public_key
}

# The provider strips tabs before it sends the key and compares without them,
# so the indented armour plans clean against the stored, unindented key.
resource "artifactory_distribution_public_key" "indented" {
  alias      = "${var.alias_prefix}-indented"
  public_key = join("\n", [for line in split("\n", var.indented_public_key) : "\t${line}"])
}
