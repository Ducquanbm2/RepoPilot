# EvidenceRef migration from 0.1-draft to 1.0-rc

Week 2 gate artifacts remain historical `0.1-draft` artifacts. The Week 2
validator in `scripts/validate_evidence_v0.ps1` still applies to those artifacts.
Use the schema and rules below for new records. Route by `schema_version`
before joining or deduplicating across producer versions.

| Relation | Subject | Object | Source range |
| --- | --- | --- | --- |
| DECLARES | Declaring package | Declared symbol | Declaration |
| DEFINED_IN | Declared symbol | Containing file | Declaration |
| IMPORTS | Importing package | Imported package | Import spec |
| REFERENCES | Nearest indexed declaration, or its package if ambiguous | Indexed symbol resolved by Go | Identifier line |

The producer emits `go.types` / `EXACT_STATIC` for all four relations.
Package variables and constants now have symbols. Normal declarations use
`go/types` object identity. Method receivers resolve to the origin of their
named type, including for pointer and generic receivers. Type aliases have
their own name and use the interface namespace if their underlying type is
an interface. Package IDs include the snapshot commit for packages in the
indexed universe. Other import targets use an unscoped package ID. The
[indexer README](../../indexer-go/README.md) lists the ID grammar.

Evidence IDs change even for otherwise unchanged records. Compute
`ev_` followed by lowercase SHA-256 hex of the UTF-8 bytes of the following
fields, joined by LF, with no trailing separator:

```text
repo_id
commit_sha
relation
subject_id
object_id
path
start_line
end_line
analysis_method
```

Line numbers in the hash are decimal integers. `artifact_hash`,
`schema_version` and `evidence_class` are outside this hash. Use the new
IDs from re-exported records when migrating. An old ID cannot serve as a
cross-version key. Repeated uses with identical endpoints and source line
share one evidence ID.

Records are emitted as UTF-8 JSONL without a BOM, in ascending
`evidence_id` order. Each record is a compact object followed by one LF.
A stream with no records is empty. The diagnostics envelope also uses
`1.0-rc`. Consumers should read the envelope and exit status before treating
a stream as complete. Exit 1 means a partial index with diagnostics and
potentially useful records. Exit 2 means the run failed.

The schema reserves future relation and evidence-class values. Test source
paths are valid in the contract. The Week 3 producer's loaded package
universe excludes test files and depends on the Go build environment.
Build settings are outside the entity ID grammar.
