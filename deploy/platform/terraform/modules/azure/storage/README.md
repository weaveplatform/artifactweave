# modules/azure/storage

One storage account and private container, without Shared Key, with Storage Blob Data
Contributor for the principals in `principals`. [`azure/single-bucket`](../../../azure/single-bucket/README.md)
calls it once, [`azure/multi-region`](../../../azure/multi-region/README.md) once per location,
[`azure/geo-replicated`](../../../azure/geo-replicated/README.md) once with a
`replication_type` that keeps Azure's own copies in the paired region,
[`azure/cdn`](../../../azure/cdn/README.md) once, with its public endpoint narrowed to
artifactweave's networks or off and Front Door reaching it over Private Link, and
[`multicloud/mirror`](../../../multicloud/mirror/README.md) once, for its Azure mirror member.
The module holds no provider block, so the caller's `azurerm` provider and subscription apply
(decision [0030](../../../../../../docs/research/decisions/0030-reference-deployments.md)).

## What it creates

- `azurerm_storage_account.blobs`: a StorageV2 account, tagged with `tags`, replicated as
  `replication_type` says, whose public endpoint answers as `public_network_access` and
  `network_rules` say.
- `azurerm_storage_container.blobs`: the private container artifactweave writes to.
- `azurerm_storage_management_policy.cleanup`: the expiry backstops below.
- `azurerm_role_assignment.app`: Storage Blob Data Contributor on the account for each of
  `principals`.

## Invariants

- No public access: the container is private and the account refuses public containers
  (`tests/security.tftest.hcl`, run `no_blob_can_be_public`).
- TLS only: HTTPS and TLS 1.2 or later (`tests/security.tftest.hcl`, run
  `plain_http_and_old_tls_are_refused`).
- Access is identity-based: Shared Key is disabled and Entra ID is the default
  (`tests/security.tftest.hcl`, run `access_is_entra_id_only`).
- Data is encrypted at rest by Azure's service-side encryption (`tests/security.tftest.hcl`,
  run `data_is_encrypted_at_rest`).
- The principals get blob data rights on this account only, and no account administration
  (`tests/security.tftest.hcl`, run `principals_get_blob_data_rights_on_this_account_only`).
- Tags reach the account, the one resource that takes them (`tests/security.tftest.hcl`, run
  `tags_reach_the_account`).
- `<store_prefix>_uploads/` expires after 2 days (`tests/lifecycle.tftest.hcl`, run
  `abandoned_uploads_expire_after_two_days`).
- Each `expiring_prefixes` entry expires after its days (`tests/lifecycle.tftest.hcl`, run
  `expiring_prefixes_expire_after_their_days`).
- The account keeps one region's copies unless `replication_type` says otherwise
  (`tests/inputs.tftest.hcl`, runs `the_account_keeps_one_region_by_default` and
  `replication_type_reaches_the_account`).
- `secondary_host` is the paired region's read endpoint, `<account>-secondary`, when
  `replication_type` keeps a readable copy (RAGRS, RAGZRS), and null otherwise
  (`tests/inputs.tftest.hcl`, runs `a_readable_copy_has_a_secondary_host` and
  `an_unreadable_copy_has_no_secondary_host`).
- The public endpoint answers any network by default; `public_network_access` turns it off,
  and `network_rules` limits it to the addresses and subnets given (`tests/inputs.tftest.hcl`,
  runs `the_public_endpoint_takes_any_network_by_default`,
  `public_network_access_reaches_the_account` and `network_rules_deny_every_other_network`).
- `store_prefix` is normalised as the backend does: no leading slash, one trailing slash
  (`tests/inputs.tftest.hcl`, runs `store_prefix_gains_a_trailing_slash` and
  `store_prefix_loses_a_leading_slash`).

## Accepted findings

| ID | Resource | Why |
|---|---|---|
| AZU-0012 | `azurerm_storage_account.blobs` | By default the account takes connections from any network, because artifactweave and the clients its signed URLs serve have no fixed addresses; with Shared Key off, every request still needs an Entra ID token or a user delegation SAS. A caller behind Front Door's Private Link narrows it with `public_network_access` and `network_rules`. |
| AZU-0057 | `azurerm_storage_account.blobs` | No Storage Analytics logs: the activity log records the management calls. |
| AZU-0058 | `azurerm_storage_account.blobs` | `replication_type` defaults to LRS: a mirror member keeps one region's copy and the mirror the others; a caller that wants Azure's geo-replication asks for it. |
| AZU-0060 | `azurerm_storage_account.blobs` | Microsoft-managed keys; a customer-managed key would add a Key Vault and its access policies to manage. |
| AZU-0061 | `azurerm_storage_account.blobs` | No infrastructure (double) encryption: service-side encryption already applies, and the setting can only be chosen when the account is created. |

## Usage

Scenarios in this repository use the relative source, `../../modules/azure/storage`; anyone
else can use the git source, which names the current release.

```hcl
module "storage" {
  source = "git::https://github.com/weaveplatform/artifactweave.git//deploy/platform/terraform/modules/azure/storage?ref=v0.10.0" # x-release-please-version

  account_name        = "artifactweaveexample"
  resource_group_name = "artifactweave-example-rg"
  location            = "uksouth"
  principals          = { app = { principal_id = "00000000-0000-0000-0000-00000000000a" } }
}
```

## Reference

Generated by terraform-docs (`make deploy-docs`).

<!-- BEGIN_TF_DOCS -->
### Requirements

| Name | Version |
| ---- | ------- |
| terraform | >= 1.17 |
| azurerm | ~> 5.9 |

### Providers

| Name | Version |
| ---- | ------- |
| azurerm | 5.9.0 |

### Modules

No modules.

### Resources

| Name | Type |
| ---- | ---- |
| [azurerm_role_assignment.app](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs/resources/role_assignment) | resource |
| [azurerm_storage_account.blobs](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs/resources/storage_account) | resource |
| [azurerm_storage_container.blobs](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs/resources/storage_container) | resource |
| [azurerm_storage_management_policy.cleanup](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs/resources/storage_management_policy) | resource |

### Inputs

| Name | Description | Type | Default | Required |
| ---- | ----------- | ---- | ------- | :------: |
| account\_name | Storage account name: 3 to 24 lowercase letters and digits, globally unique. | `string` | n/a | yes |
| container | Blob container artifactweave writes to (blob.azure.container). | `string` | `"artifactweave"` | no |
| expiring\_prefixes | Further blob prefixes, from the container's root, whose blobs expire after the given number of days, for example { "scratch/" = 1 }. | `map(number)` | `{}` | no |
| location | Region of the account, for example uksouth. | `string` | n/a | yes |
| network\_rules | The only networks the public endpoint takes requests from, when public\_network\_access is Enabled: public IPv4 addresses or CIDR ranges (ip\_rules) and subnet IDs with the Microsoft.Storage service endpoint (subnet\_ids). Null takes requests from any network. Azure applies IP rules only to requests from other regions; a client in the account's own region needs a subnet rule. | ```object({ ip_rules = optional(list(string), []) subnet_ids = optional(list(string), []) })``` | `null` | no |
| principals | Principals that get Storage Blob Data Contributor on the account, by a static name (app, operator), so the plan does not wait for their object IDs. principal\_type (User, Group or ServicePrincipal) is optional; naming it spares Azure a directory lookup, which a newly created identity may not answer yet. | ```map(object({ principal_id = string principal_type = optional(string) }))``` | n/a | yes |
| public\_network\_access | Whether the account's public endpoint takes requests at all: Enabled (from the networks network\_rules allows, or from any network without it) or Disabled, when only private endpoints, such as Front Door's Private Link, reach it. | `string` | `"Enabled"` | no |
| replication\_type | How Azure keeps copies of the account's data: LRS or ZRS within the region, GRS, RAGRS, GZRS or RAGZRS in its paired region too. | `string` | `"LRS"` | no |
| resource\_group\_name | Resource group to create the account in. | `string` | n/a | yes |
| store\_prefix | Blob prefix artifactweave writes under in the container (blob.azure.prefix), normalised as the backend does: no leading slash, one trailing slash. Its \_uploads/ blobs expire after two days. | `string` | `""` | no |
| tags | Tags for the storage account, the one resource here that takes them. | `map(string)` | `{}` | no |

### Outputs

| Name | Description |
| ---- | ----------- |
| account | The storage account's name, for blob.azure.account. |
| container | The container's name, for blob.azure.container. |
| host | The account's blob endpoint host, where its signed URLs point. |
| id | The storage account's resource ID, which a Front Door origin's Private Link targets. |
| network\_access | Who reaches the account's public endpoint: public is Enabled or Disabled, and with Enabled, ip\_rules and subnet\_ids list the only networks it answers, or are empty when it answers any. |
| secondary\_host | The blob endpoint host of Azure's read-only copy in the paired region (<account>-secondary), which a user delegation SAS minted for the account also reads, when replication\_type is RAGRS or RAGZRS; null otherwise, since a GRS or GZRS copy can be read only after a failover. |
| signed\_url\_prefix | What a signed URL for a blob in this container starts with after the scheme. |
<!-- END_TF_DOCS -->
