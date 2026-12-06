# Techlog

An append-only log of engineering events: what happened to a system, and what led to it. Techlog gives AI agents an MCP interface and everyone else an HTTP API and a web UI, on one port, from one binary.

The event model and the ideas behind it are documented on the [website](https://techlog-e7k.pages.dev/). This repository holds the Go server and the Claude plugin.

## Run it

```bash
go run ./cmd/techlog seed     # optional: load the Spring Spin example story
go run ./cmd/techlog serve    # http://localhost:8080
```

- UI: <http://localhost:8080/>. Browse and filter events, open one to see its links, follow a system's timeline, or "walk through" the story around any event.
- API: `/api/v1`. For example `curl 'localhost:8080/api/v1/events?q=canary'`.
- MCP: `/mcp` (streamable HTTP).

Data lives in `share/techlog.db` (git-ignored). Events require an `idempotency_key`, unique per actor. When upgrading from a version without it, or from one that still had the event `status` field, delete the old database first (`make flush`): the schema changed in place and there is no migration, and the old `status NOT NULL` column rejects every insert. Flags: `--addr` (default `localhost:8080`; use `:8080` to listen on all interfaces), `--db`, `--store` (only `sqlite` so far), and the search-by-meaning flags below. There is no authentication and nothing is signed, so keep it on localhost or a trusted network.

## Search by meaning (optional)

`techlog_recall_events` finds events by meaning, so a query worded differently from the event still finds it. Each event's summary is embedded with Ollama and stored in Qdrant. SQLite stays the source of truth, and keyword search (`techlog_search_events`) is unchanged.

The memory is off unless the server starts with `--qdrant`:

```bash
make memory-up                                        # Qdrant and Ollama in Docker
make memory-pull                                      # the embedding model, once
go run ./cmd/techlog serve --qdrant localhost:6334
```

- New events are indexed as they are recorded. Events recorded before the memory was on, or while Qdrant or Ollama was down, are missing from it. Run `go run ./cmd/techlog reindex --qdrant localhost:6334` to rebuild the index from every event. Reindex also repairs a change of embedding model.
- A record never fails because of the memory. If Ollama or Qdrant is unreachable, the event is still stored and the failure is logged.
- Other flags: `--qdrant-collection` (default `techlog_events`), `--ollama` (default `http://localhost:11434`), `--embed-model` (default `nomic-embed-text`).
- `make memory-down` stops the containers and keeps their data.

## Use it from Claude

```bash
claude mcp add --transport http techlog http://localhost:8080/mcp
```

That connects the tools: `techlog_search_events`, `techlog_get_system_history`, `techlog_get_event`, `techlog_record_event`, `techlog_link_events`. When the server runs with `--qdrant`, `techlog_recall_events` joins them.

Then install the plugin, which adds the `/techlog:problem`, `/techlog:proposal` and `/techlog:welcome` skills and the `techlog:record` skill that teaches Claude when to record an event, which type to use, and how to link it to earlier events:

```
/plugin marketplace add regeda/techlog
/plugin install techlog@techlog
```

Working from a checkout of this repo, add the marketplace from the local path instead: `/plugin marketplace add /path/to/this/repo`.

To try it without installing, start Claude Code with `claude --plugin-dir ./plugin`. `/techlog:welcome` explains the rest: connecting the server, switching the development plugin (default `superpowers`), and the config files in `plugin/config/`. `make plugin` installs it from this checkout and `make plugin-remove` undoes it.

## HTTP API

| Route | Purpose |
|---|---|
| `POST /api/v1/events` | Record an event (the server assigns the id) |
| `GET /api/v1/events/{id}` | One event with its incoming and outgoing links |
| `GET /api/v1/events?q&system&type&since&until&limit` | Search, newest first |
| `GET /api/v1/systems` | Known systems |
| `GET /api/v1/systems/{system}/history` | Latest events of one system, oldest first |
| `POST /api/v1/links` | Link two existing events |

Events are validated against the draft 0.1 JSON Schema in `internal/event/schema/event.json`. A bad event gets a `422` whose `error.details` lists the JSON Pointer path of each problem.

## Layout

```
cmd/techlog/          the binary: serve, seed, reindex
internal/event/       event types, ids, JSON Schema validation
internal/store/       the Store interface and a contract test suite
internal/store/sqlite/  the SQLite backend (pure Go, no cgo)
internal/memory/      search by meaning: Ollama embeddings in Qdrant
internal/service/     use cases; the API, MCP and UI call only this
internal/api/ mcpserver/ ui/   the three front doors
plugin/                 the Claude plugin: skills, config, help pages
docker-compose.yml      Qdrant and Ollama for search by meaning
.claude-plugin/         the marketplace file that lists the plugin
```

## Add a storage backend

1. Create `internal/store/<name>/` implementing `store.Store`.
2. Call `storetest.Run` from its tests. If the contract suite passes, the backend is correct.
3. Add a case for it in `storeFlags.open` in `cmd/techlog/main.go`.

## Install

Install the latest released binary for Linux or macOS (amd64 or arm64):

```bash
curl -sSfL https://raw.githubusercontent.com/regeda/techlog/main/install.sh | sh
```

The script checks the download against the release's `checksums.txt` before it installs anything. It puts `techlog` in `$HOME/.local/bin` and tells you if that directory is not on your `PATH`. Set `INSTALL_DIR=/some/dir` to install elsewhere, or `VERSION=v1.2.3` to install a specific release.

## Releasing

Push a tag that starts with `v` and CI tests it, builds the binaries and publishes the release:

```bash
git tag vX.Y.Z && git push origin vX.Y.Z
```

A tag without the `v` prefix does nothing.

## Develop

```bash
make            # list the tasks
make run        # build and serve; pass flags with ARGS="--addr :9090"
make tools      # once: install golangci-lint (into bin/, version pinned in the Makefile)
make check      # lint and test; run before committing
```

The integration tests need Qdrant and Ollama running, so they are separate from `make test`:

```bash
make memory-up && make memory-pull
make test-integration
```

`make flush` deletes the database after asking (`FORCE=1` skips the prompt, `DB=path` picks the file); `make reset` flushes and reloads the example story. Also `make build`, `make seed`, `make test`, `make lint`, `make fmt`. Lint rules are in `.golangci.yml`.

The smoke test in `cmd/techlog` starts a real server on a local port.
