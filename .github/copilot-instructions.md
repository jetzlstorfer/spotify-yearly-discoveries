# Copilot Instructions

## Build & Test

```bash
go build -o spotify-yearly-discoveries ./cmd/spotify-yearly-discoveries  # build main binary
go test ./...                                                            # run all tests
go test -tags azurefunctions ./cmd/spotify-yearly-discoveries             # Functions handlers and cold-start fixtures
make test-web                                                            # UI and offline shell
go test ./cmd/spotify-yearly-discoveries/ -run TestServeConfig           # run a single test
make lint                                                                # run linters
```

## Architecture

This is a Go application with two modes of operation, sharing core logic:

- **Batch mode** (`make run`): Scans the user's Spotify playlists for songs released in a given year, filters by library status, and populates a target playlist. Configured entirely via environment variables (see `env` file).
- **Web mode** (`make serve` / `-web` flag): OAuth-based mixtape UI for browsing yearly discoveries, publishing read-only tapes, and explicitly creating new private playlists. Uses `//go:embed` for static assets from `cmd/spotify-yearly-discoveries/web/`.
- Web writes are explicit: users can confirm a new private Spotify playlist or publish a read-only website tape. Shared selections persist in local `SHARE_DATA_DIR` or private Azure Blob Storage when `SHARE_BLOB_ENDPOINT` is configured; share records never include Spotify metadata or OAuth tokens.

### Code layout

- `cmd/spotify-yearly-discoveries/` — Main binary. `main.go` has batch logic, `server.go` has web server + OAuth + in-memory session/cache management, `playlists.go` has shared playlist-fetching used by both modes.
- `cmd/get-token/` — Standalone helper that runs a local OAuth flow on port 8888 to obtain and save a Spotify token for batch mode.
- `internal/randutil/` — Crypto-random hex string helper used by both commands.
- `cmd/spotify-yearly-discoveries/shared_tapes.go` — Durable share records, owner-only management, and public read-only tape pages. Public song metadata is fetched with app-only Spotify credentials.
- `cmd/spotify-yearly-discoveries/shared_tapes_blob.go` — Blob-backed share persistence using the app's user-assigned managed identity.
- `functions/host.json` and `cmd/spotify-yearly-discoveries/functions_main.go` — Flex Consumption uses an empty route prefix and sends the whole site through `newWebMux`. Keep the queue worker and 03:00 UTC cleanup on that same app. Only personalized routes should load encrypted session state.
- `infra/` — Bicep for the Flex app, identity, storage and queue. Production deploys run manually from `main` through the protected `production` environment and need the `CANONICAL_HOSTNAME` variable. The custom domain and its managed certificate are bound outside Bicep. App Service platform authentication stays disabled because Go handles sign-in. Never point local fixtures at production storage.

### Spotify API interaction

All Spotify API calls go through [`zmb3/spotify/v2`](https://github.com/zmb3/spotify/v2). The API paginates results (100 items per page for playlist tracks, 50 for user playlists). Library-check calls (`UserHasTracks`) are batched at 50 tracks. Both batch and web modes handle pagination with offset-based loops that check `page.Next == ""` to stop.

## Conventions

- **Structured logging**: Use `log/slog` throughout — never `fmt.Println` or `log.Printf` for operational output.
- **Environment-driven config**: All runtime configuration comes from environment variables (see `env` file template). No config files or CLI flags beyond `-web` and `-port`.
- **Embedded static assets**: Web UI files in `cmd/spotify-yearly-discoveries/web/` are embedded at compile time via `//go:embed`. Changes to HTML/CSS take effect on rebuild, not at runtime.
- **Tests use `httptest`**: Server tests use `httptest.NewRequest`/`httptest.NewRecorder` rather than starting a real HTTP server. Test functions follow table-driven style with `t.Run` subtests.
- **Frontend tests**: `make test-web` runs dependency-free Node tests for the inline UI code and service worker. It needs Node 20+; CI runs the same test files directly.
