# A genuine attested Python distribution

`pypi-attestations verify` trusts Sigstore's public roots only, so no generated
document can stand in for this one. The files are `sampleproject` 4.0.0, the
Python Packaging Authority's example project (MIT; its `LICENSE.txt` is inside
both archives), read on 2026-12-28 for `pypi_remote.feature`. Nothing runs or
installs them.

| File | Source | SHA-256 | Changed |
|---|---|---|---|
| `sampleproject-4.0.0-py3-none-any.whl` | `https://files.pythonhosted.org/packages/d7/73/c16e5f3f0d37c60947e70865c255a58dc408780a6474de0523afd0ec553a/sampleproject-4.0.0-py3-none-any.whl` | `c23e447ea90d796d1e645c35c4b2de125040add12a845825546f91c93f391b6b` | no |
| `sampleproject-4.0.0.tar.gz` | `https://files.pythonhosted.org/packages/48/8c/c18d25735962870ccb6d1cd2ac7bde40008a332211055e260cb7ec4c6bab/sampleproject-4.0.0.tar.gz` | `0ace7980f82c5815ede4cd7bf9f6693684cec2ae47b9b7ade9add533b8627c6b` | no |
| `provenance.json` | `https://pypi.org/integrity/sampleproject/4.0.0/sampleproject-4.0.0-py3-none-any.whl/provenance` | `418da7504bfb4e28f8ec2bdbbea158f785ffc4746fe48b87c7407e252e74c441` | no |

`provenance.json` attests the wheel, and names the repository whose workflow
published it, `https://github.com/pypa/sampleproject`. The source archive is there
to be refused with it.
