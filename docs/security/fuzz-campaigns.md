# Fuzz campaigns

The three-OS Go test matrix runs the reviewed seed corpora with the race detector.
Each new target also gets a bounded ten-minute campaign outside CI. To repeat a
campaign, check out its recorded commit and run its command from the repository
root with `GOWORK=off` and the recorded Go version. These campaigns used `GOMAXPROCS=2`.

## Targets

| Target | Package | Drives | Property |
| --- | --- | --- | --- |
| `FuzzPatternMatch` | `internal/kernel/antpath` | Pattern compilation and matching | The matcher agrees with the reference implementation. |
| `FuzzPatternMatchAllBelow` | `internal/kernel/antpath` | Folder and descendant matching | A folder-wide match includes every descendant. |
| `FuzzParseScope` | `internal/kernel` | Scope parsing, rendering and narrowing | The rendered scope fits its limit, parses back to the same scope and narrows itself. |
| `FuzzXetWireParsing` | `internal/artifacts/ecosystem/huggingface/xet` | Xorb and shard parsing | Both parsers return without panicking. |
| `FuzzPDBKey` | `internal/artifacts/ecosystem/nuget` | PDB key extraction and symbol paths | Each generated key forms a valid symbol path. |
| `FuzzLayoutCompile` | `internal/artifacts/core/layout` | Compile, check, match, read, build, descriptor detection, version tokens and prefixes | Checker and compiler agree. Errors have the documented classes and every module read has matching coordinates. |
| `FuzzLayoutTranslate` | `internal/artifacts/core/layout` | Translation, read translation and remote paths | Successful translations have unique, readable destinations. Errors have the documented classes and same-layout reads preserve their input. |
| `FuzzAQLParse` | `internal/artifacts/core/aql` | Parser, repository resolution, both SQL compilers and the domain evaluators | Accepted queries fit the rune limit and all stages return without panicking. Parse errors have the documented classes. |
| `FuzzArchiveClean` | `internal/platform/archive` | Entry name normalization | Every successful result cleans to itself. Nonempty results are canonical relative item paths. Refusals wrap `ErrUnusable`. |
| `FuzzArchiveScan` | `internal/platform/archive` | Sniff, scan, streaming tar scan, entry and file reads | Walks respect entry, file and tar inflation limits. In-memory reads produce the documented error classes. |
| `FuzzExplode` | `internal/artifacts/core/item` | Archive deployment and repository contents | Successful extraction stays within its folder and limits. Failed atomic extraction leaves no entries beneath the folder. |
| `FuzzStructuredFields` | `internal/federation/core/peer` | Structured-field dictionaries and inner lists | Accepted member values survive canonical serialization. Refusals wrap `errStructured`. |
| `FuzzParseSignature` | `internal/federation/core/peer` | Signature parsing, verification and serialization | Accepted signatures round-trip. The RFC vector verifies and refusals have the documented classes. |
| `FuzzContentDigest` | `internal/federation/core/peer` | Content digest checking and SHA-256 extraction | Generated digests verify, accepted digests contain the body's SHA-256 and refusals wrap `ErrDigest`. |
| `FuzzParseVersion` | `internal/federation/core/peer` | Protocol version parsing | Accepted components fit nine digits and round-trip. Refusals wrap `ErrVersion`. |
| `FuzzPairingTokenParse` | `internal/federation/core/pairing` | Pairing token decoding, verification and signing | Accepted claims are complete and survive re-signing. Verification checks the named key and signature. |
| `FuzzReadFrame` | `internal/workers/adapters/sandbox` | Worker pipe frame decoding and encoding | Oversized lengths consume only the prefix, clean EOF is distinct from protocol failure and re-encoded frames are stable. |
| `FuzzSCIMFilter` | `internal/access/core/scim` | SCIM filter parsing, type checks and matching | Nothing over the length bound is accepted, every refusal is a 400 `invalidFilter`, and an accepted filter matches every fixture resource without panicking. |
| `FuzzSCIMPatch` | `internal/access/core/scim` | SCIM PATCH parsing and application | The input resource is unchanged after `Apply`, no accepted result holds a multi-valued attribute over the member bound, and refusals have the documented classes. |

## Campaigns

| Target | Result | Executions | Duration | Commit | Go | Command | Findings |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `FuzzLayoutCompile` | pass | 13601369 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzLayoutCompile$' -fuzztime 10m ./internal/artifacts/core/layout` | fixed in this pull request (`internal/artifacts/core/layout/folders_internal_test.go`) |
| `FuzzLayoutTranslate` | pass | 7097895 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzLayoutTranslate$' -fuzztime 10m ./internal/artifacts/core/layout` | none |
| `FuzzAQLParse` | pass | 25146922 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzAQLParse$' -fuzztime 10m ./internal/artifacts/core/aql` | none |
| `FuzzArchiveClean` | pass | 35422823 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzArchiveClean$' -fuzztime 10m ./internal/platform/archive` | none |
| `FuzzArchiveScan` | pass | 30234876 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzArchiveScan$' -fuzztime 10m ./internal/platform/archive` | none |
| `FuzzExplode` | pass | 167871 | 10m | `dc531cfb9` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzExplode$' -fuzztime 10m ./internal/artifacts/core/item` | none |
| `FuzzStructuredFields` | pass | 27067929 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzStructuredFields$' -fuzztime 10m ./internal/federation/core/peer` | none |
| `FuzzParseSignature` | pass | 27520572 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzParseSignature$' -fuzztime 10m ./internal/federation/core/peer` | none |
| `FuzzContentDigest` | pass | 23464601 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzContentDigest$' -fuzztime 10m ./internal/federation/core/peer` | none |
| `FuzzParseVersion` | pass | 37915080 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzParseVersion$' -fuzztime 10m ./internal/federation/core/peer` | none |
| `FuzzPairingTokenParse` | pass | 27312470 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzPairingTokenParse$' -fuzztime 10m ./internal/federation/core/pairing` | none |
| `FuzzReadFrame` | pass | 2002441 | 10m | `3db899c34` | go1.27.3 | `go test -run '^$' -fuzz '^FuzzReadFrame$' -fuzztime 10m ./internal/workers/adapters/sandbox` | fixed in this pull request (truncated frame classification, `TestUnitProtocolRefusesMalformedFrames`) |
| `FuzzSCIMFilter` | pass | 11395382 | 10m | `77c6107cd` + SCIM-03 | go1.27.5 | `go test -run '^$' -fuzz '^FuzzSCIMFilter$' -fuzztime 10m ./internal/access/core/scim` | none |
| `FuzzSCIMPatch` | pass | 14411372 | 10m | `77c6107cd` + SCIM-03 | go1.27.5 | `go test -run '^$' -fuzz '^FuzzSCIMPatch$' -fuzztime 10m ./internal/access/core/scim` | none |

The six decoder campaigns ran on 2026-12-10. The five peer logs identify
`3db899c34965e8d5bec6422379013864d7c597a0` and Go 1.27.3 on darwin/arm64.
The passing `FuzzReadFrame` log records 2,002,441 executions, `PASS` and
`ok` in 601.222s. Its header omits the commit and Go version, so the frame
row uses the accompanying run notes for those two fields. An earlier attempt
stopped because Go could not create its cache directory.

The frame fix preceded the campaign. `TestUnitProtocolRefusesMalformedFrames`
checks that an incomplete body reports `ErrProtocol` and `io.ErrUnexpectedEOF`.
Only a clean end between frames reports `io.EOF`.

The two SCIM campaigns ran on 2026-12-23 with `GOMAXPROCS=2` on darwin/arm64, on the
tree of the change that adds the targets
([SCIM-03](https://github.com/weaveplatform/artifactweave/issues/2686)); the commit
named is its parent. `FuzzSCIMFilter` ended `ok` in 600.624s and `FuzzSCIMPatch` in
600.385s, and neither wrote a failing input.
