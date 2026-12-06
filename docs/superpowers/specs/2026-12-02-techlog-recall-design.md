# Search by meaning for Techlog events: design

Date: 2026-12-02
Problem: `evt_MX65ZJ80S8A9` (Techlog has no vector search on input, so people and agents can only find past events by keyword and miss events described in different words).

## Intent

Let a person or an agent find past Techlog events by meaning. Keyword search (SQLite FTS5) misses an earlier event when the words differ: "login is slow" does not find "authentication latency went up". The new search returns the nearest events for a free-text query, whatever the wording.

Success: a query worded in words the events do not use returns the right event near the top, where keyword search returns nothing or the wrong events.

## Goals

- Find events by meaning, through one new MCP tool, `techlog_recall_events`, with `query` and optional `system`, `types` and `limit`.
- Embed each event's summary when it is recorded, and keep the vector in Qdrant.
- Keep SQLite as the only source of truth for events.
- Repair the vector index from SQLite with one command, `techlog reindex`.

## Non-goals

- Forgetting or retiring events. Events stay immutable. A `valid_to` field is a later step (see After the first version).
- A REST route for recall, a search box in the UI, and indexing beyond the summary (component, evidence). Each waits for a need.
- Background workers. Indexing is synchronous.
- Changing the database schema or the event schema.

## Anti-goals

- A record that fails, or hangs, because the memory is down. Techlog must keep recording with the memory off or unreachable.
- Recall that claims a score threshold or a confidence it does not have. Recall always returns the nearest events, even unrelated ones.

## Constraints

- Techlog today is one binary with a SQLite file and no other service. That stays true when the memory is off.
- `CGO_ENABLED=0` builds must keep working for the release.
- Embeddings come from Ollama's HTTP API, with `nomic-embed-text` (768 dimensions, cosine distance).
- Vectors live in Qdrant. The official Go client speaks gRPC, on port 6334.

## Approaches considered

1. **Standalone service.** A second Go service with its own REST API (remember, recall, forget), its own Qdrant payload holding the text, and its own namespace field. Rejected: it duplicates storage, the API and the MCP plumbing that Techlog already has, its memories are not linked to Techlog's history, and agents would need a second connection.
2. **Vectors stored in SQLite.** Rejected: Qdrant is the chosen vector store, and a second vector store inside SQLite adds a dependency and a second index to maintain.
3. **Built into Techlog (chosen).** Techlog events are the memories. The summary is embedded when the event is recorded, the vector goes to Qdrant, and recall loads the events from SQLite. One new MCP tool. Off unless `--qdrant` is set.

Trade-offs of the chosen approach: the binary grows by several megabytes (the Qdrant client brings gRPC and protobuf), `go.mod` gains the Qdrant client and its dependencies, and a record takes longer while the embedding runs (usually well under a second, longer on the first call while Ollama loads the model).

## Design

### Record

The event is written to SQLite. Then the summary is embedded by Ollama, and the vector is upserted to Qdrant. The memory steps run after the commit, under a timeout of a few seconds. If they fail, Techlog logs the error and the record still succeeds.

### Recall

The query is embedded. Qdrant returns the nearest event IDs with scores, with filters on `system` and `type` when given. Techlog loads those events from SQLite, drops any ID that SQLite does not have (stale vectors), and returns the events with their scores.

### Point identity and payload

- Qdrant point ID: a UUID version 5 derived from the event ID. The same event always maps to the same point, so indexing twice is harmless.
- Payload: `event_id`, `system`, `type`. The text stays in SQLite.
- Collection: `techlog_events`, created at first use, with cosine distance and the vector size taken from the first embedding. A keyword payload index on `system`.

### Embedding prefixes

`nomic-embed-text` expects a task prefix on every input, and Ollama does not add it. Indexing prepends `search_document: `; recall prepends `search_query: `. Changing either later needs `techlog reindex`.

### Layout

```text
internal/memory/
├── ollama.go        # Embed(ctx, text) and a ping on /api/version
├── qdrant.go        # ensure collection, upsert (Wait: true), search, recreate
├── memory.go        # Index, Recall, Reindex
└── *_test.go
internal/service/    # calls memory after a record; new Recall method; option in the style of WithClock
internal/mcpserver/  # registers techlog_recall_events when the memory is set
cmd/techlog/         # new flags on serve; new reindex command
docker-compose.yml   # qdrant (6334) and ollama, with volumes
```

### Flags

| Flag | Default | Meaning |
|------|---------|---------|
| `--qdrant` | empty | Qdrant gRPC address, for example `localhost:6334`. Empty means the memory is off. |
| `--qdrant-collection` | `techlog_events` | Collection name. |
| `--ollama` | `http://localhost:11434` | Ollama address. |
| `--embed-model` | `nomic-embed-text` | Embedding model. |

If the collection exists with another vector size, Techlog stops and says to run `techlog reindex`.

### Rules

1. The memory is off by default. With `--qdrant` unset, `techlog_recall_events` is not registered and nothing else changes.
2. A record never fails because of the memory (see Record).
3. `techlog reindex` recreates the collection and indexes every event from SQLite. It covers the first backfill, events missed while Qdrant or Ollama was down, a change of model, and `make flush`.
4. Recall drops IDs that SQLite does not have.
5. Recall limit: default 5, maximum 100.

## Testing

Unit tests, run by `make test` and CI: the Ollama client against an `httptest.Server` (success, non-200, empty list, timeout, prefixes); record with Ollama returning 500 (the event is still in SQLite and the record succeeds); memory off (no recall tool); point ID determinism.

Integration tests, behind the `integration` build tag and run by `make test-integration` against real Qdrant and Ollama: store, identical query, different wording (asserts rank, not score), system isolation, type filter, limit cap, persistence across a second service, reindex, reindex twice, stale vector. Each run uses its own collection, deleted on cleanup. An unreachable service fails the run; it does not skip.

Manual check in Claude: start Qdrant, Ollama and Techlog with the memory on, seed the sample data, and reconnect the MCP server. Then ask a question about a seeded event in words the event does not use, and compare `techlog_search_events` with `techlog_recall_events`. Recall should put the right event near the top where keyword search finds nothing or the wrong ones. Also check that a record still succeeds with Ollama stopped, and that `techlog reindex` makes that event recallable once Ollama is back.

## Left to the builder

- The exact helper names of the Qdrant Go client and the current Ollama response shape. Check them against their documentation at the start of the build.
- Whether the sample data has enough similar events for the manual check to be meaningful.

## Calls made here (not asked)

- No REST recall route, no forget or health routes. Recording is the remember step, events are immutable, and the startup log reports whether the memory is reachable.
- The namespace is the event's `system`.
- The memory uses Techlog's own MCP connection, so no new connection is needed.

## After the first version, if the check passes

1. `valid_to`: a nullable column on `events`, kept out of the immutable event JSON and merged in on read, with recall leaving out retired events.
2. The `record`, `problem` and `proposal` skills use `techlog_recall_events` in their search step.
3. A REST route for recall and a search box in the UI.
4. Indexing more than the summary.
