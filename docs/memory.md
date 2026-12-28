# Aestus memory system

Aestus is a file first memory system extracted from LuckyAgent. Its durable source of truth is an Obsidian compatible Markdown vault; no external Obsidian application is required.

## Four layers

1. **Short term** — `memory/shortterm` keeps the most recent messages and compresses overflow into a deterministic structured summary. `SessionShortTermStore` keeps buffers isolated by session.
2. **Mid term** — `memory/midterm` writes `SessionSummary` records under a caller supplied directory, normally `30_Sessions`. `SearchSummaries` skips legacy single-line templates that report zero assistant replies and contain only counts or a copy of the prompt. The reader checks the old generator’s limit of three excerpts and 80 Unicode characters per excerpt, plus an optional truncation marker. It keeps summaries with decisions, open questions, code context or additional lines searchable. An apparent second sentence on the same line is also retained. Legacy notes have no reliable authorship marker, so this can retain a multi-sentence prompt and can still hide an edit indistinguishable from a short single prompt. The original notes remain available through `Get` and `ListAll`. On reopen, search includes manual headings and conclusions below the generated footer. The reader accepts LF and CRLF, checks revisions against the original bytes, and skips a generated footer only when its contents still match the structured fields.
3. **Durable** — `memory.Store` persists facts, preferences, rules, projects, decisions, and graph concepts as Markdown notes. `Search`, `Activate`, `Route`, and `GraphTopology` operate on this vault.
4. **Tidal reranking** — `memory/tidal` adjusts post recall ordering from weak feedback. `TidalStore` keeps its optional SQLite telemetry separate from the Markdown source of truth.

## Packages

| Import | Owns |
| --- | --- |
| `github.com/yurika0211/aestus/memory` | Durable vault: save, search, graph, route, hygiene |
| `github.com/yurika0211/aestus/memory/note` | `Entry`, `Tier`, and the route-policy data stored on a note |
| `github.com/yurika0211/aestus/memory/policy` | Route-policy normalization and evaluation |
| `github.com/yurika0211/aestus/memory/maintain` | Turn counters and maintenance cadence |
| `github.com/yurika0211/aestus/memory/shortterm` | In-process conversation buffer |
| `github.com/yurika0211/aestus/memory/midterm` | Session summary notes |
| `github.com/yurika0211/aestus/memory/tidal` | Post-recall rerank and SQLite telemetry |

`memory` re-exports the note, policy, maintenance, short-term, mid-term, and tidal names, so `memory.Entry`, `memory.NewStore`, `memory.NewShortTermBuffer`, `memory.NewMidTermStore`, and `memory.NewTidalMemoryReranker` still work. Import a subpackage directly when a caller only needs that layer.

`note` owns the record and does not import the vault. `policy` evaluates rules against those records. `maintain` only counts turns. `tidal` does not import `memory`; `memory/tidal_adapter.go` converts durable entries into the tidal note type.

Inside `memory`, files stay split by vault responsibility: `store.go` loads the vault, `note.go` renders Markdown, `graph.go` rebuilds wikilinks, `concepts.go` holds built-in concept rules, `temporal.go` resolves superseded notes, and `match.go` scores lexical overlap. Shared frontmatter splitting lives in `internal/notemd`.

## Durable vault

Create a store with an explicit directory:

```go
store, err := memory.NewStore("./.aestus/memory")
```

The first open creates `00_Index`, `10_Profile`, `20_Projects`, `30_Sessions`, `40_Decisions`, `50_Facts`, `60_Rules`, `70_Concepts`, `70_Trajectories`, `90_Archive`, and `.lh-index`. Category folders and the YAML frontmatter schema are kept compatible with LuckyAgent vaults.

An entry records its tier, importance, access timestamps, tags, wikilinks, aliases, temporal state, route policies, and stable block ID. Search combines lexical matching with importance, recency, access, and optional one or more graph hops.

A wikilink is one note-to-note edge. `[[note#heading#^block|text]]` and an embed keep the heading, block, display text, and embed on that edge; they do not create extra nodes. A name that matches more than one note stays unresolved and lists the candidates instead of picking the first registered note. `Activate` and `Route` keep the stored note whole and attach the named heading or block as an excerpt, so a caller can inject that section with `SelectContextText`. `BacklinksFor` returns each written mention with the sentence around it. `UnlinkedMentions` lists a plain-text title or alias without creating an edge. `RenameNotes` rewrites incoming wikilinks that used the old filename and leaves the heading, block, and display text in place.

## Lifecycle operations

- `Save`, `SaveWithTier`, and `SaveWithOptions` write notes and merge duplicates.
- `Expire`, `Decay`, `Promote`, `Summarize`, `Delete`, and `Dedup` maintain entries.
- `AuditHygiene`, `QuarantineDirty`, `DeleteDirty`, and `RestoreHygiene` apply deterministic hygiene rules.
  Duplicate detection compares active notes in the same scope and category. `IncludeInactive` still reports other findings on historical notes.
  An isolated concept is a bare-name stub only if its short body matches its filename without the extension. Review renamed concepts separately.
- `MigrateGraphMemory` and `RenameNotes` help normalize older vaults while retaining source notes.

See the focused recipes in `docs/tools/memory/` and the API documentation generated by `go doc ./memory`.
