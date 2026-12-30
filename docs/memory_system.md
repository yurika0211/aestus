# Aestus memory architecture

Aestus keeps memory inspectable on disk and treats Markdown notes as the durable source of truth. The design was extracted from LuckyAgent and keeps its Obsidian folder names, frontmatter, wikilinks, aliases, temporal fields, and block IDs.

## Recall pipeline

```text
query
  -> lexical and alias terms
  -> direct memory activation in the visible scope
  -> evidence filtering before graph seeds
  -> optional wikilink/backlink/tag graph spread
  -> optional tidal rerank
  -> ordered SearchResult values
```

`Store.Search` uses `DefaultActivationOptions`, including one graph hop by default. Call `Activate` directly when a caller needs score components and graph paths. `Route` uses a bounded, read only activation path and returns typed constraints, risks, required tools, and temporal notes from matching `RoutePolicy` values.

Active recall matches ASCII terms at word boundaries and keeps Han substring matching. A literal single character is still searchable. English question words and auxiliaries are ignored as isolated seeds when the query has content terms. Explicit historical searches retain the broader term list.

When a complete phrase is present, a match on just one of its words does not become a seed through repeated tags, popularity or tier. With a stronger alternative, a single inferred term appearing on its own in at least three visible notes and at least 10% of the visible store also needs corroboration. An explicit link can still surface a related note. A shared tag alone cannot reintroduce a rejected match. After graph discovery, the filter checks typed policy predicates against active, visible direct hits and evidence reached by the bounded walk. A matching rule and its supporting states remain eligible alongside the fact, without becoming extra graph seeds. The usual result limit and final policy evaluation still apply. Equal scores favor newer notes, then the smaller note ID in lexical order.

For a single request, overlapping alias lists count as one topic. A visible note covering two topics or an exact multiword phrase can displace a background match that relies on only one of those expansions. Such a note may still connect a graph walk to a stronger result. Explicit names, matching inline links, section references, state records and routing constraints retain their evidence. Filtering precedes truncation and access accounting.

A narrow English lexical fallback pairs a freight object with a transport event on both sides. The vocabulary draws on [ParcelDelivery](https://schema.org/ParcelDelivery) and [DeliveryEvent](https://schema.org/DeliveryEvent). It does not use embeddings or generate graph seeds. It requires an unqualified request and one eligible event. It excludes completion, cancellation, return and negation cues from this fallback. It cannot identify an order or determine its actual status. Ordinary literal matches remain available.

## Short and mid term state

`ShortTermBuffer` is volatile process state. It retains a bounded window of `ConversationTurn` values and emits a structured summary when messages overflow the window. `Message` is deliberately local and provider neutral so callers can convert the context to any chat API.

`MidTermStore` writes structured `SessionSummary` records as Markdown. Use a directory such as `filepath.Join(vaultDir, "30_Sessions")` and a bounded summary count. `GenerateSessionSummary` provides a deterministic extractor for topics, decisions, questions, and code context.

## Tidal reranker

A read updates the access timestamp. If this moves a note into the first time bucket and no matching feature has observations there, the reranker can use the note's creation age. That bucket must meet the sample minimum for a category, tag or paired category or tag. Even a partial recent observation prevents fallback. The feedback store and timestamps are unchanged by this calculation.

The default settings only change scores. With aggressive feedback settings the memory adapter can omit a competing result for the same exact query alias. This requires negative feedback that reduces its score by more than half, plus a positively reinforced alternative scoring more than twice as high. This filter runs before access accounting and does not edit either note. A weak score is not proof that a note is obsolete.

The tidal component is optional and conservative. It is a post recall reranker, so a store remains useful without it and the base activation score remains dominant. A typical setup is:

```go
tidalStore, err := memory.OpenTidalStore("./.aestus/runtime/tidal_memory.db")
if err != nil { /* handle error */ }
defer tidalStore.Close()

reranker, err := memory.NewPersistentTidalMemoryReranker(
    memory.DefaultTidalRerankerConfig(), tidalStore,
)
if err != nil { /* handle error */ }
store.SetActivationReranker(reranker)
```

The SQLite tables record query, recall, feedback, and learned response kernel data. They are runtime telemetry, not the durable memory vault. Applications can call `ObserveFeedback` on the reranker and keep the telemetry path entirely optional.

## Hygiene and migration

Hygiene checks are deterministic and inspect empty content, raw conversation fragments, secret-like strings, prompt injection text, expiry, low confidence long term entries, duplicates, conflicting state, and oversized content. Quarantine archives a note for review; deletion physically removes it. Graph migration and note rename operations are explicit so applications can dry run before mutating a vault.

## Research provenance

The original LuckyAgent design notes discuss a tidal or response-kernel model. Aestus implements the practical minimum: feedback driven coarse age buckets applied after recall. It does not claim that the research hypotheses are proven.
