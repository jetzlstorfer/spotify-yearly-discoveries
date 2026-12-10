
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

Launch an interactive web UI to browse your discoveries by release year. The UI starts with the current year, lets you keep or skip tracks, and creates a new private playlist only after you confirm:

```
make serve
```

Before running locally, copy `env` to `.env`, set `SPOTIFY_ID` and `SPOTIFY_SECRET`, then add `http://127.0.0.1:8080/callback` to your Spotify application's Redirect URIs. Set `REDIRECT_URI` to that same URL in `.env`. Playlist creation is private and uses the selected songs from the year currently shown.

The browser can reopen the identity-free app shell offline after it has loaded once. The app does not persist Spotify discoveries or API responses in browser storage; browsing your years, creating playlists, and managing shares still require a network connection and a valid Spotify session. A year already loaded in an open tab may remain visible in memory until that tab is closed or reloaded. Shared tapes require a connection but do not require viewers to sign in.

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

Azure deployments use a private Blob Storage container instead of a file mount, which is unsupported in Container Apps Express. The templates configure `SHARE_BLOB_ENDPOINT`, `SHARE_BLOB_CONTAINER` (default `tapes`), and the app's user-assigned managed identity client ID in `AZURE_CLIENT_ID`. The identity receives **Storage Blob Data Contributor** on that container only; no storage key or SAS is needed. This runtime identity is distinct from the GitHub Actions service principal. Storage and transaction charges apply, and role assignments can take time to propagate after initial deployment.

Setting `SHARE_BLOB_ENDPOINT` selects Blob Storage; invalid configuration or storage failures are reported rather than silently falling back to local files. When it is unset, local file storage remains available without Azure credentials. Switching backends does not migrate existing records. Existing Azure file shares are not deleted by the incremental template deployment.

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

## Deploy to Azure Container Apps

The repo includes Bicep infrastructure templates and a GitHub Actions workflow for automated deployment.

### Prerequisites

1. An Azure subscription
2. A resource group (e.g. `rg-spotify-yearly-discoveries`)
3. An Azure AD app registration with federated credentials for GitHub Actions OIDC — the service principal needs **Contributor** + **User Access Administrator** roles on the resource group

### GitHub repository configuration

Add the following **secrets** in your repo settings under *Settings → Secrets and variables → Actions*:

| Secret | Description |
|---|---|
| `AZURE_CLIENT_ID` | App registration (service principal) client ID |
| `AZURE_TENANT_ID` | Azure AD tenant ID |
| `AZURE_SUBSCRIPTION_ID` | Azure subscription ID |
| `SPOTIFY_ID` | Spotify OAuth client ID |
| `SPOTIFY_SECRET` | Spotify OAuth client secret |
| `SPOTIFY_TOKEN` | Full JSON content of your OAuth token file (generated via `make token`) |

Add the following **variable**:

| Variable | Description |
|---|---|
| `AZURE_RESOURCE_GROUP` | Name of the resource group to deploy into |

### Deploy

Push to `main` or trigger the workflow manually. The pipeline will:

1. Deploy/update Azure infrastructure (ACR, Container App Environment, private Blob Storage, and container-scoped identity permissions)
2. Build and push the Docker image to ACR
3. Update the Container App with the new image

After the first successful deployment, the app URL is printed in the workflow output.

### Manual infrastructure deployment

Deploy `infra/main.bicep` first with `appName`, then build and push the application image to its `acrLoginServer` output. Deploy `infra/app.bicep` with that `containerImage`, the Spotify credentials, and the infrastructure outputs `environmentId`, `identityId`, `identityClientId`, `acrLoginServer`, and `shareBlobEndpoint`. Both deployments must use the same resource group and `appName`; the GitHub Actions workflow shows the complete parameter wiring.

## Contribute
Feel free to open a PR or issue.
