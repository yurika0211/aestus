# Incremental Markdown commits

Use one writer per vault. Opening `./.aestus/memory` still reads every Markdown file outside `.lh-index` and `.obsidian` and reconstructs the graph. It also records the digest of the exact bytes parsed. No on-disk graph cache or migration is required. Missing vault folders and the index readme are initialized on first open.

A change stages only the affected IDs under the store lock. Promotion, access counters and temporal changes leave graph postings alone. Changes to names, tags, links, content or paths remove the old contributions and insert new ones in ID order. Deleting a target retains incoming links from other notes. Permission-filtered activation still builds a graph over the authorized set. Administrative rename scans the vault for duplicate IDs and reconciles external changes. Use a fresh store after external edits. There is no background watcher.

A writer syncs and closes a same-directory private temp before publishing via rename. Temp names end in `.tmp` and are ignored on restart. Each write or deletion checks the source revision. Conflicting edits and duplicate IDs are refused. Resolve duplicate notes manually or review the dry run of `RenameNotes` before applying its backup plan. Revision checks cannot serialize concurrent external writers between check and rename. Filesystem rename semantics apply. Directory entries are not synced for power-loss durability.

Under a write error each completed operation remains visible. Unpublished edits are rolled back. A replacement state is written before marking older notes superseded, a summary before source removal, and a new session summary before capacity eviction. A failed batch may leave both old and new versions or a renamed file with pending link edits. Inspect and reopen the vault before retrying. Count-only pruning APIs count successful removals. Session summaries also use single-file replacement and refuse stale edits.

Recall updates counters immediately in memory. They are checkpointed with the next write of that note, `FlushAccessStats()`, or `Close()`. Check the returned error. Abrupt exits may lose pending counters. No background worker or changes to access weighting are required.

## Reproduce

Run `go test ./memory -run '^$' -bench '^BenchmarkVaultPersistence$' -benchtime=1x -count=1`. Use the same benchmark file with the base revision. Each size uses generated Markdown in a temporary directory. Setup, mtime reset and output measurement are outside the promotion timer. File counts use changed mtimes. Bytes measure resulting note payloads, excluding filesystem metadata. Open measures a new store with OS caching possible. Rebuild measures only the graph. Single samples are illustrative.

## Windows measurements

Windows amd64, Go 1.25.0, i7-12700H, `CGO_ENABLED=0` for both benchmark runs. The base is `752577e`. Runs overlapped compilation and disk activity. File counts are the primary result. Timings are wall-clock observations under load and should not be used as latency guarantees.

| Notes | Revision | Files | Payload bytes | Promote ms | Open ms | Full graph ms |
|---:|---|---:|---:|---:|---:|---:|
| 100 | base | 100 | 36,228 | 110.99 | 41.53 | 0.93 |
| 100 | incremental | 1 | 354 | 12.21 | 75.26 | 2.22 |
| 1,000 | base | 1,000 | 365,304 | 1,494.72 | 428.27 | 8.93 |
| 1,000 | incremental | 1 | 354 | 119.36 | 372.32 | 13.12 |
| 10,000 | base | 10,000 | 3,683,100 | 34,287.48 | 18,162.41 | 175.25 |
| 10,000 | incremental | 1 | 354 | 16.87 | 12,678.80 | 154.48 |

Full rebuild and open still scale with the vault. Duplicate lookup and filtered activation may still scan visible notes. Access-only changes do not trigger graph maintenance. The measurements above do not cover process termination, power loss, POSIX permissions, network filesystems or multi-writer use.
