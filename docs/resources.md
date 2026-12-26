# Versioned resources for durable notes

The Go API in `memory/resource` stores local originals independently from the durable note vault. The host owns import, authorization and extraction. No model, vector database, network client, service change or format migration is required. Use one writer per resource directory and protect that directory with the same care as its source files.

## Files and recovery

Open the vault at `./.aestus/memory` and the registry separately at `./.aestus/resources`. Keep both in backups. Import through `Registry.Import(ref, filename, mime, reader, byteLimit)` with a stable host-assigned ID and an explicit immutable version. A bounded reader streams into a private temporary file. The registry publishes a complete object before publishing its JSON metadata. An interrupted import can leave an unreferenced object or a temp file. Reimporting identical input reuses the object. No automatic garbage collection runs. Deleting or expiring a note never deletes the binary.

- `objects/<sha256>` contains the original bytes. Different logical references can share one object. Filenames and user IDs never become paths. A rooted filesystem and derived relative paths restrict access.
- `metadata/<key>.json` stores the ID, version, original filename, declared MIME, size, relative URI and SHA-256. The key hashes ID, a zero byte and version. Reusing one version with different metadata or content returns `ErrConflict`. The caller supplies the MIME and must validate content before rendering.
- `annotations/<key>.json` holds source-bound fragments and typed edges. Supply the original hash, source, generator version, timestamp and optional confidence. Locators support a one-based page, millisecond range or normalized image rectangle. Summary, OCR, subtitles and transcripts are supplied by the host. A new annotation set replaces the previous set for that version. The original remains immutable.

The Markdown frontmatter records the following references.

```yaml
resources:
  - id: inspection
    version: "1"
  - id: recording
    version: "3"
```

Use `SaveOptions.Resources` through `Remember` or `SaveWithOptionsResult`. The host validates grants on writes and can use the proposed entry in `EntryFilter`. Duplicate references collapse in order. Conflicting versions in a single note fail. Use separate notes for different versions. A reference may be unresolved while importing or moving an archive. Resource-bearing notes are excluded from automatic text-only duplicate pruning and compaction. Existing tier, temporal and expiry rules still apply.

## Search and evidence

Call `Store.RecallResources(ctx, registry, ResourceQuery{...})`. Set a trusted `EntryFilter` for note visibility and a separate `Permit` callback for each reference and level. Both are required. Callbacks must be pure. Do not accept scope or a grant directly from a prompt. Reading a note exposes its references to that note's readers. Keep sensitive titles and secrets out of IDs. File access from outside these APIs is controlled by the host.

1. **L0** checks visible, active notes after temporal resolution. Existing lexical, alias, tag and wikilink scoring provides candidates. The view is rebuilt per request and keeps the graph walk within authorized notes. Only the allowed metadata is inspected. Missing originals and damaged records appear in `Broken`.
2. **L1** requires description permission. Scan the initial candidates and widen if evidence is weak or conflicting. The defaults are 4 initial files, 32 files total, 256 KiB of encoded annotations and 5 returned results. The annotation limit per record is 8 MiB. `Truncated` signals a partial search. Limits cover file scans and annotation bytes, not the in-memory note snapshot or optional index execution. Direct matches can suggest one hop of typed relations between visible versions. Semantic similarity remains an inference. An edge alone cannot establish a claim.
3. **L2** requires original permission plus an explicit `OriginalWindow{Ref, Offset, Length, Budget}`. This path bypasses optional indexes. The registry verifies the complete local object hash and returns only the requested bytes, at most 64 MiB. The window budget caps returned bytes. Disk reads include the whole object for integrity. Original bytes are excluded from JSON. The host translates page, time and region locators into appropriate decoding requests and adjudicates discrepancies.

For an original image, verbatim quote, exact number or known conflict, set `Exact` or `Conflict`. Some literal query terms also trigger the gate. Discovery then withholds fragment text and returns evidence locators with `NeedsOriginal`. Never answer these requests from a summary. If a grant, locator or original is missing, report uncertainty. A successful byte read still requires interpretation by the host. Low or absent source confidence, and hits lacking matching fragment evidence, are marked uncertain.

`BM25`, `Text` and `Visual` are independent optional `ResourceIndex` implementations. They receive the query and authorized description references only. A host enabling an index is responsible for its own data protection, cancellation and scoped candidate selection. Unavailable lanes are reported separately. No built-in embedding, OCR engine, media decoder or external transport is installed. Rebuild external indexes from the registry and authorized notes at any time. The default path uses local lexical matching and graph evidence.

## Calibration and checks

`Components`, `Scores`, `Via`, `From`, `NoteID` and fragment evidence explain each result. The rank adds bounded positive lane scores and fixed relation boosts. `MinScore` (default 0.1) and `MinConfidence` (default 0.5) are configurable heuristics. `Calibrated` stays false. These values do not estimate the probability of correctness. Keep query, scoped expected references, graded relevance, approved evidence locations and required read level separate from predictions for future human evaluation. No human labels or calibration metrics are included.

Run `go test ./...` and `go test -race ./memory/... ./internal/notemd`. Synthetic tests cover identity conflicts, duplicate bytes, corruption, reimport, missing references, authorization, temporal filtering, inaccurate tags, optional index failure, budgets and original reads. They exercise storage and retrieval contracts using synthetic bytes. Real media decoding, human relevance and host integration remain separate validation tasks.
