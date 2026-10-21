# aestus-memory sidecar

`cmd/aestus-memory` serves one vault over local HTTP so a host in another
language can use Aestus recall, versioned state and lifecycle without
reimplementing them. The vault must have a single writer: run one sidecar per
vault.

```
AESTUS_MEMORY_DIR=.aestus/vault   # durable notes (use a dedicated vault)
AESTUS_MIDTERM_DIR=<dir>/30_Sessions
AESTUS_MEMORY_ADDR=127.0.0.1:18787
AESTUS_MEMORY_TOKEN=              # optional bearer token
go run ./cmd/aestus-memory
```

All endpoints are `POST` JSON; unknown fields are rejected.

| Endpoint | Purpose |
|---|---|
| `/v1/recall` | Recall with `visibility` `shared` (default) or `private`, tag/category filters, optional graph/explain. Returns short/mid-term context when `session_id` and `scope` are given. |
| `/v1/remember` | `append`, `upsert_state` (`state_key`) or `supersede`. `visibility: private` requires `scope`. |
| `/v1/forget` | Delete one private note, only for the scope that owns it. |
| `/v1/turn` | Feed finished turns to the short-term buffer; triggers summarize/expire/decay. |
| `/v1/maintenance` | Admin: expire, decay, dedup, promote, delete, compact, hygiene, stats. Not scope-checked; keep it off untrusted callers. |
| `/healthz` | `GET`, liveness and note count. |

## Ownership

The host supplies `scope` (`environment`, `tenant_id`, `user_id`, `role_id`);
the sidecar turns it into `scope:*` tags. Callers cannot pass `scope:` tags.

- `shared` sees notes with no private scope tag, or `scope:global`.
- `private` sees only notes carrying every scope tag of the caller; an empty
  scope matches nothing.
- Short-term buffers and mid-term summaries are keyed by `tenant/user/session`.

Notes written by another tool without scope tags are shared. Do not point the
sidecar at a vault that stores private notes in other metadata.
