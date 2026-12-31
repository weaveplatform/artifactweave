# lifecycle: stages and the order a project promotes through

Manage release stages in code: two global stages and one project stage
(`platform_lifecycle_stage`), and the ordered stages that releases of a project pass
(`platform_lifecycle`). Use it when a project needs more steps than the built-in `DEV` and
`PROD`. A stage and an environment are one record, so each stage is also an environment that
a repository or a role can name.

## What it configures

- `project.lifecycle`: the project `tflc`, which owns a stage and a lifecycle.
- `platform_lifecycle_stage.global`: the global stage `TFQA`. It gives no category, so the
  provider sends its default, `promote`.
- `platform_lifecycle_stage.project`: the stage `tflc-UAT` of the project. The name of a
  project's stage starts with the project's key and a hyphen.
- `platform_lifecycle_stage.spare`: the global stage `TFSPARE`, of category `none` in
  revision 1 and `promote` from revision 2. A lifecycle lists `promote` stages only.
- `platform_lifecycle.project`: the project's promote stages, in order. `PROD` is always the
  release stage after them and is not listed.

| `revision` | Promote stages of the project |
|---|---|
| 1 | `DEV`, `TFQA`, `tflc-UAT` |
| 2 | `DEV`, `tflc-UAT`, `TFSPARE` |
| 3 | `DEV` |

The reference does not manage the global lifecycle, which every installation has and which a
`platform_lifecycle` without `project_key` would change. The server's own tests prove that one.

## Prerequisites

- A running artifactweave and its base URL without `/artifactory`.
- An admin access token.
- Terraform 1.17 or later, `jfrog/platform` 2.2.11 and `jfrog/project` 1.9.9, as pinned in
  `versions.tf` and `.terraform.lock.hcl`.
- An Access version of 7.155.0 or later. artifactweave reports 7.155.0 by default. If you
  lower `compat.artifactory_version`, the provider refuses both lifecycle resources with
  "Incompatible Access version".

## Inputs to set

```hcl
url      = "https://artifacts.example.com"
revision = 1
```

Pass the token through the sensitive `TF_VAR_access_token` environment variable.
`project_key`, `global_stage_name` and `spare_stage_name` have defaults you can keep or
change.

## Applying it

```sh
terraform init
terraform apply
terraform plan
```

The follow-up plan is empty. Apply again with `revision = 2` to change the category of the
spare stage in place and list it; that plan is empty afterwards too. The lifecycle takes its
names from the stage resources, so Terraform changes a stage before the lifecycle that lists
it.

### Importing it

A global stage imports by its name, a project's stage by its name and the project's key, and
the project and its lifecycle by the project's key:

```sh
terraform import project.lifecycle tflc
terraform import platform_lifecycle_stage.global TFQA
terraform import platform_lifecycle_stage.spare TFSPARE
terraform import platform_lifecycle_stage.project tflc-UAT:tflc
terraform import platform_lifecycle.project tflc
```

The first plan after the import updates the project, whatever the server holds, because of
what `jfrog/project` 1.9.9 does not import:

- It sets `use_project_role_resource`, `use_project_user_resource`,
  `use_project_group_resource` and `use_project_repository_resource` to `true`. They are
  switches of the provider, which its import leaves unset; the server does not hold them.
- It drops `tflc-build-info` from `repos`. While the switches are unset, the provider reads
  the project's repositories into its state, and the server creates that one with every
  project. The apply takes it out of the state and leaves it in the project.

Apply that plan before you destroy anything. The plan after it is empty.

## Security

The access token is a sensitive input and stays out of ordinary plans and logs. Terraform
state can retain it, so keep it private. A stage and a lifecycle grant nothing by themselves:
who may change them is decided by administrator rights on the platform or on the project.

## Teardown

Apply `revision = 3` first, then run `terraform destroy`:

```sh
terraform apply -var revision=3
terraform destroy -var revision=3
```

The provider's delete of `platform_lifecycle` sends no request, so a destroy leaves the
project's lifecycle as it is. A stage that a lifecycle names answers 409 to a delete, and the
destroy then fails. Revision 3 takes the stages out of the lifecycle. Do the same in your own
configuration: remove a stage from every lifecycle before you remove the stage.

The destroy deletes the three stages and the project, and the project's lifecycle goes with
the project.

## How this scenario is tested

The required Terraform conformance lane runs this reference against its own temporary server
through `test/terraform/run.sh`. The driver applies the three revisions in turn. After each
it requires an empty plan, and `tools/lifecycleproof` compares the server with the `fixture`
output: the category, scope and project of each stage, the order of the project's lifecycle,
the lifecycles the project's stage is used in, and the project's environments. For revision 2
it also requires that the spare stage was changed and not replaced: the same time of creation
and a later time of change. Between revisions 2 and 3 the driver imports the five resources by
the IDs above into a separate state. The checker requires the first plan on that state to
make exactly the changes listed under "Importing it" and no other, the driver applies it, and
the plan after it must be empty. After `terraform destroy` the checker requires the three
stages to answer 404 and the global lifecycle to be `DEV` then `PROD`, as it was.

## Reference

Generated by terraform-docs (`make deploy-docs`).

<!-- BEGIN_TF_DOCS -->
### Requirements

| Name | Version |
| ---- | ------- |
| terraform | >= 1.17 |
| platform | 2.2.11 |
| project | 1.9.9 |

### Providers

| Name | Version |
| ---- | ------- |
| platform | 2.2.11 |
| project | 1.9.9 |

### Modules

No modules.

### Resources

| Name | Type |
| ---- | ---- |
| [platform_lifecycle.project](https://registry.terraform.io/providers/jfrog/platform/2.2.11/docs/resources/lifecycle) | resource |
| [platform_lifecycle_stage.global](https://registry.terraform.io/providers/jfrog/platform/2.2.11/docs/resources/lifecycle_stage) | resource |
| [platform_lifecycle_stage.project](https://registry.terraform.io/providers/jfrog/platform/2.2.11/docs/resources/lifecycle_stage) | resource |
| [platform_lifecycle_stage.spare](https://registry.terraform.io/providers/jfrog/platform/2.2.11/docs/resources/lifecycle_stage) | resource |
| [project_project.lifecycle](https://registry.terraform.io/providers/jfrog/project/1.9.9/docs/resources/project) | resource |

### Inputs

| Name | Description | Type | Default | Required |
| ---- | ----------- | ---- | ------- | :------: |
| access\_token | Admin access token, sent as a Bearer token. | `string` | n/a | yes |
| global\_stage\_name | Name of the global stage the project's lifecycle lists in revision 1, which is also its import ID. | `string` | `"TFQA"` | no |
| project\_key | Key of the project, which is also the prefix of its stage's name and the import ID of its lifecycle. | `string` | `"tflc"` | no |
| revision | Revision 2 makes the spare stage a promote stage and lists it in place of the global one. Revision 3 leaves DEV alone in the project's lifecycle, which a destroy needs. | `number` | `1` | no |
| spare\_stage\_name | Name of the global stage that joins the project's lifecycle in revision 2, which is also its import ID. | `string` | `"TFSPARE"` | no |
| url | Base URL of artifactweave, without /artifactory. | `string` | n/a | yes |

### Outputs

| Name | Description |
| ---- | ----------- |
| fixture | The stages and the project's lifecycle of the applied revision, which tools/lifecycleproof compares with the server. |
<!-- END_TF_DOCS -->
