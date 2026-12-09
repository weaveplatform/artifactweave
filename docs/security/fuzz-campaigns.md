# Fuzz campaigns

The three-OS Go test matrix runs the reviewed seed corpora with the race detector.
Each new target also gets a bounded ten-minute campaign outside CI. To repeat a
campaign, check out its recorded commit and run its command from the repository
root with `GOWORK=off` and the recorded Go version.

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

## Campaigns

| Target | Result | Executions | Duration | Commit | Go | Command | Findings |
| --- | --- | --- | --- | --- | --- | --- | --- |
