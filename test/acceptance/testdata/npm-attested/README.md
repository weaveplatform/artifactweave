# A genuine attested npm package

`npm audit signatures` verifies a bundle against Sigstore's public roots only, so
no generated key or bundle can stand in for these files. They were read from
registry.npmjs.org on 2026-12-28 for `npm_attestations.feature`.

| File | Source | Changed |
|---|---|---|
| `abbrev-3.0.0.tgz` | `/abbrev/-/abbrev-3.0.0.tgz` (ISC; its `LICENSE` is inside) | no |
| `packument.json` | `/abbrev` | cut to version 3.0.0, without the maintainers, the publisher and the registry's internal fields |
| `attestations.json` | `/-/npm/v1/attestations/abbrev@3.0.0` | no |
| `keys.json` | `/-/npm/v1/keys` | no |

`attestations.json` holds npm's publish attestation, which names the first key of
`keys.json`, and the SLSA v1 provenance bundle, whose certificate is in the bundle.
`abbrev` was chosen because it has no dependencies and no `publishConfig`, whose
`provenance` would conflict with `npm publish --provenance-file`.

The step that serves them replaces the registry's own address in the packument with
the fake upstream's. npm signs neither URL.
