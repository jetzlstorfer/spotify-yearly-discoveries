
# Spotify Yearly Discoveries

I wanted to know which songs I've discovered in a given year and added to my playlists that are actually _from_ that year. Therefore I made this small program.

## Why?
A lot of "best of 202x" / "top 202x songs" / "best artists 202x" lists contain songs that might have received heavy airplay in 202x but are actually not even from 202x — probably 202x-1 or even earlier. This is totally fine. But for myself I wanted to find out which songs I discovered in a particular year that are _actually_ from that year.

## What it's doing
The program checks all playlists whose name contains the value of `YEAR_TO_CHECK` (e.g. "2025") and looks for songs that are actually released in that year _and_ have been added to your library (❤️ in Spotify). If both conditions are true it adds those songs to the specified target playlist.

Set `ONLY_LOVED_SONGS=false` to also include tracks that are **not** in your library (🤍 in Spotify).

There is also a **web UI** mode (see below) that lets you browse your yearly discoveries interactively, share a read-only tape on this website, or save selected songs to a new private Spotify playlist.

Here are my playlists for [2022](https://open.spotify.com/playlist/4AJnjP36kH39gQhgZFL8Ff?si=0f8b2b44f7ca4208), [2021](https://open.spotify.com/playlist/3qDtmE3TrHkjVOow3rM3BY?si=8f212c2c8f0148ee), [2020](https://open.spotify.com/playlist/2D0NidVJbZfnR4wmvYSRiA?si=tVTpL61pRGWypiROYqdeqQ), [2019](https://open.spotify.com/playlist/0uwZfzhqw2G5id1El0oCJE?si=WFk_PEYZSpijQ4gdnYOsXQ).

## How to use it
- Create a [Spotify application](https://developer.spotify.com/dashboard/applications) to receive a client ID and secret
- Create a new (empty) playlist for the songs to be stored in
- Have [Go](https://go.dev/) 1.27+ ready on your machine **or** use the provided [Docker](#docker) image
- Adapt values in the `env` file and copy or rename it to `.env`

### Develop with Podman

The Dev Container includes Go, Make, Node 24, the same golangci-lint release as CI, Azure CLI/Bicep, Functions Core Tools, and Azurite. It needs neither Docker-in-Docker nor host credential mounts. On Windows, start your existing machine with `podman machine start`, set the VS Code user setting `"dev.containers.dockerPath": "podman"`, then choose **Dev Containers: Reopen in Container**. If your network requires an npm proxy, set `NPM_CONFIG_REGISTRY` before launching VS Code or the CLI.

With the Dev Container CLI, the equivalent from the repository root is:

```shell
devcontainer up --docker-path podman --workspace-folder .
devcontainer exec --docker-path podman --workspace-folder . make lint
```

In the container, `go test ./...`, `go test -tags azurefunctions ./cmd/spotify-yearly-discoveries`, and `make test-web` cover the two Go builds and frontend. `make serve` uses the workspace's ignored `.env` and serves the UI at `http://127.0.0.1:8080`. Leave host port 8080 free so the Spotify redirect URI works without changes. Azurite can emulate storage, but it does not emulate Azure managed identity.

## Environment variables

```
SPOTIFY_ID=        # Spotify client ID — register your app at https://developer.spotify.com/
SPOTIFY_SECRET=    # Spotify client secret
REDIRECT_URI=     # e.g. http://127.0.0.1:8080/callback for local web mode
PLAYLIST_ID=       # target playlist ID, e.g. 4AJnjP36kH39gQhgZFL8Ff
TOKEN_FILE=mytoken.txt
LOG_FILE=log.txt
ONLY_LOVED_SONGS=true  # set to false to include tracks not saved to your library
YEAR_TO_CHECK=2025
SHARE_DATA_DIR=.data/shares  # persistent directory for shared tape selections
SESSION_ENCRYPTION_KEY=     # Azure Functions only: base64-encoded 32-byte key
```

## Run it (CLI / batch mode)

1. Generate and store the OAuth token
    ```
    make token
    ```

2. Run the program — it will populate your target playlist
    ```
    make run
    ```

3. Open your playlist 🕺
    ```
    make open-playlist
    ```
    If this command doesn't work, open the playlist manually in the browser or Spotify client.

## Web UI

Launch an interactive web UI to browse your discoveries by release year. The UI starts with the current year, lets you keep or skip tracks, and creates a new private playlist only after you confirm. In Azure, long scans are queued and the browser polls for completion instead of holding a long API request:

```
make serve
```

Each year has one complete tracklist, with no A/B split or tape-duration limit. Search by song, artist or album, or sort by release date, title or artist. Skipped songs stay in place; search only filters the view and never changes the songs kept for recording or sharing. The meter shows the proportion of discoveries kept, not remaining tape capacity.

Before running locally, copy `env` to `.env`, set `SPOTIFY_ID` and `SPOTIFY_SECRET`, then add `http://127.0.0.1:8080/callback` to your Spotify application's Redirect URIs. Set `REDIRECT_URI` to that same URL in `.env`. Playlist creation is private and uses the selected songs from the year currently shown. The tape from the page (year, colors and total duration) is rendered in the browser and uploaded as the playlist's cover art. This needs the `ugc-image-upload` Spotify permission, so sessions started before it was added must log out and in again; without it the playlist is still created, just without the cover.

After a tape loads, the app saves its song data in IndexedDB on that device. Previously downloaded private years reopen offline; public shared tapes are also available offline after they have been visited. The service worker caches only the identity-free app shell and static assets, never API responses. Browser storage is not encrypted and can be evicted by the browser. Logging out clears private tape copies; signing in to another Spotify account clears the prior account's private copies. If a shared link is revoked, its local copy is removed the next time the device reconnects and receives the not-found response. Revocation cannot be checked while offline.

The server starts on `http://127.0.0.1:8080` by default. You can also pass a custom port; if you do, update the registered and configured redirect URI to match:

```
go run ./cmd/spotify-yearly-discoveries -web -port 9090
```

### Share my tape

**Share my tape** asks for confirmation before creating an unlisted, read-only `/t/<random-id>` website link. It includes every currently kept song, in the displayed order, for the selected year. It does not create or modify any Spotify playlist.

Anyone with the link can view that tape without Spotify login, and recipients can forward the link. Account details, source playlist names, skipped songs, and other years are not exposed. The song selection is fixed when shared; later edits require a new link. Song details are fetched from Spotify on each visit, with unavailable tracks shown in their original positions rather than silently removed.

Links survive logout and app restarts until their owner revokes them through **Manage shared tapes** after signing in with the same Spotify account. Revocation deletes the server-side selection record and blocks subsequent requests; it cannot recall content a recipient has already viewed or copied.

Shares store only the random share ID, a hashed owner reference, selected track IDs, year, and creation time, not song metadata, artwork, OAuth tokens, or source playlist names. No metadata or share records are cached by the service worker.

Local development uses `SHARE_DATA_DIR` (default `.data/shares`). Keep this directory private, persistent, and backed up; losing it loses the links. The file-backed store is intended for a single replica.

Azure deployments preserve the existing private Blob Storage account for shared tape selections and encrypted `function-state`. The user-assigned Functions identity receives **Storage Blob Data Contributor** only on the `tapes` and `function-state` containers. A separate storage account handles Functions host state, deployment packages, and the discovery queue, keeping those broader host permissions away from share data. No storage key or SAS is configured in the app. Storage and transaction charges apply, and role assignments can take time to propagate after initial deployment.

Setting `SHARE_BLOB_ENDPOINT` selects Blob Storage; invalid configuration or storage failures are reported rather than silently falling back to local files. When it is unset, local file storage remains available without Azure credentials. Switching backends does not migrate existing records.

Local links beginning with `127.0.0.1` or `localhost` only work on that computer. Use the deployed website for sharing with others. Spotify availability and app API access still apply; a link is not an offline export.

For frontend regression checks, run `make test-web` with Node 20+ installed. The tests use Node's built-in runner and do not require npm dependencies.

## Docker

A `Dockerfile` is included for running the batch mode in a container:

```bash
docker build -t spotify-yearly-discoveries .

docker run --rm \
  --env-file .env \
  -v "$(pwd)/mytoken.txt:/app/mytoken.txt" \
  spotify-yearly-discoveries
```

Make sure your `.env` file and token file are present before running the container.

For persistent web shares in Docker, mount a volume and point `SHARE_DATA_DIR` at it, for example `-v yearly-tapes:/data/shared-tapes -e SHARE_DATA_DIR=/data/shared-tapes`. Do not rely on the container's writable layer for share storage.

## Deploy to Azure Functions Flex Consumption

One Go deployment serves the embedded site and `/api/*` on one HTTPS origin. `webApi` receives the original path with no host prefix. `discoveryWorker` processes `discovery-jobs`; `cleanupState` runs at 03:00 UTC. The Flex plan has no always-ready instances. Static requests incur Functions execution and egress charges, but do not load or refresh encrypted sessions. The Go app handles sign-in itself, so App Service platform authentication stays disabled.

Go serves `/`, `/index.html`, both FAQ paths, and `/t/{id}` explicitly; missing assets and unknown APIs return 404. HTML and the root-scoped `/sw.js` use `no-store`, the stable CSS URL requires revalidation, and session responses are private.

### Prerequisites

1. An Azure subscription
2. A resource group (e.g. `rg-spotify-yearly-discoveries`)
3. A protected GitHub `production` environment with required reviewers and a `main` branch restriction. Configure the Azure OIDC federated credential for the `repo:<owner>/<repo>:environment:production` subject. The deployment principal needs **Contributor** and **User Access Administrator** on the resource group.
4. A custom domain for the app (see below)

### GitHub repository configuration

Add these **secrets** in your repo settings under *Settings → Secrets and variables → Actions*:

| Secret | Description |
|---|---|
| `AZURE_CLIENT_ID` | App registration (service principal) client ID |
| `AZURE_TENANT_ID` | Azure AD tenant ID |
| `AZURE_SUBSCRIPTION_ID` | Azure subscription ID |
| `SPOTIFY_ID` | Spotify OAuth client ID |
| `SPOTIFY_SECRET` | Spotify OAuth client secret |
| `SESSION_ENCRYPTION_KEY` | Base64-encoded 32-byte random key for encrypting server-side session and job records |

Add the following **variables**:

| Variable | Description |
|---|---|
| `AZURE_RESOURCE_GROUP` | Name of the resource group to deploy into |
| `CANONICAL_HOSTNAME` | The app's lowercase DNS name only, without a scheme, port, path or trailing slash |

### Custom domain

The template sets `REDIRECT_URI` to `https://<CANONICAL_HOSTNAME>/api/callback` but does not bind the domain or issue its certificate. Once per installation:

1. At your DNS provider, add a CNAME from the hostname to the Function App's `*.azurewebsites.net` name, and a TXT record `asuid.<hostname>` with the app's custom domain verification ID. If the DNS provider proxies traffic (for example Cloudflare), keep the CNAME DNS-only so Azure can issue the certificate.
2. Add the hostname to the Function App and bind a free App Service managed certificate (SNI). Flex Consumption stores the certificate on the app itself.
3. Register `https://<hostname>/api/callback` as a redirect URI of the Spotify app.

Incremental deployments keep the hostname binding and certificate.

### Build and test

Pull requests and pushes to `main` only validate and package. CI runs the Go, tagged Functions, UI and worker tests, checks both Bicep files and builds the CLI. It starts the exact Linux ZIP under Core Tools with isolated Azurite, dummy credentials and non-routable application storage endpoints. The native check covers trigger indexing, public routes, headers, redirects, bad state and unauthorized writes. The tagged Go tests use fake Spotify, queue and Blob transports for the signed-in flow across fresh muxes and caches.

To run the host check in the Linux dev container with ports 7071 and 10000–10002 free:

```bash
package=$(mktemp -d)
CGO_ENABLED=0 go build -tags azurefunctions -o "$package/app" ./cmd/spotify-yearly-discoveries
cp functions/host.json "$package/"
(cd "$package" && zip -q site.zip host.json app)
bash functions/smoke.sh "$package/site.zip"
```

This builds for the local Linux architecture. CI targets Linux amd64. The ZIP contains only `app` and `host.json` at its root. The smoke test links `bin/app` to the extracted binary for Core Tools and never rebuilds it. Never point a local or test worker at production storage or queues.

### Deploy

Run **Build and deploy Go Functions** on `main` with **deploy** selected and approve the `production` environment. It applies the incremental template, sets `REDIRECT_URI` from `CANONICAL_HOSTNAME` and promotes the checksum-verified ZIP from that run through OIDC. Before changing the template, preview it with `az deployment group what-if --resource-group "$AZURE_RESOURCE_GROUP" --parameters infra/main.bicepparam`, supplying the parameters through the environment.
### Persistent settings

The deployed app includes songs that are not saved to your library by default (the `onlyLovedSongs` Bicep parameter is `false`). Set it to `true` to keep only songs you have saved (❤️); a scanned tape is cached for an hour per setting, so changing it takes effect on the next scan.

Shared tape selections live in the private `tapes` storage account and container, so tape links survive redeployments and hostname changes.

Keep `SESSION_ENCRYPTION_KEY` unchanged: replacing it invalidates encrypted sessions, jobs, and cached server-side discovery results. For a **new, isolated** installation only, generate a base64-encoded 32-byte key with `openssl rand -base64 32` and store it as the `SESSION_ENCRYPTION_KEY` GitHub secret.

## Contribute
Feel free to open a PR or issue.
