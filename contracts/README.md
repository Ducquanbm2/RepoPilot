# Contracts

[EvidenceRef 1.0-rc](evidence_ref.schema.json) defines the canonical record
for one directed evidence edge. The schema uses JSON Schema Draft 2020-12.
The [migration note](../docs/contracts/evidence-ref-1.0-rc-migration.md)
defines endpoint identity, hashing, serialization and compatibility with Week 2.

The [Week 1 design draft](../docs/gate_evidence/w1/a/evidence-contract-draft.md)
records the original EvidenceRef and diagnostics proposal.

The producer checks that the cited physical source range satisfies
`1 <= start_line <= end_line <= total source lines` and hashes the raw source
bytes. Those checks require the source and cannot be performed by JSON Schema
alone. The Week 3 producer excludes Go test files. The schema accepts those
paths for other producers.

Track B review covers the schema and entity identity grammar. Track C can
use the [semantic golden JSONL](../indexer-go/testdata/w3_semantics/evidence.golden.jsonl)
as the input to its downstream consumer test.
