# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

Spotify listeners reviewing music they discovered through their own playlists. The primary user profile and usage setting were not confirmed.

## Product Purpose

Help listeners find songs they discovered in a given year that were actually released in that year, rather than merely becoming popular then. Success means quickly finding and enjoying those songs.

## Positioning

The product organizes a listener's own playlist discoveries by the songs' actual release year, making a personal year-in-music view distinct from general "best of" popularity lists.

## Capabilities and Constraints

- The web UI browses playlist tracks by actual release year, shows song and album details, and sorts by release date, artist, or title.
- The requested experience prioritizes the current year; older years remain available but secondary, each with its own tape.
- The web UI can create a new private Spotify playlist from selected discoveries after explicit user confirmation; it does not modify existing playlists.
- The current web response includes no per-user listening-count field. Personalized play-frequency sorting is an open feasibility question; release-date or alphabetical sorting are available fallbacks, and popularity must not be presented as personal listening frequency.
- The CLI batch mode writes discoveries to its configured target playlist.
- Sharing publishes the currently kept songs as a read-only website tape without creating a Spotify playlist. Anyone with the unlisted link can view it without signing in.
- Shared selections are fixed when published and persist until owner revocation. Only selection IDs and ownership records are stored durably; Spotify metadata is refreshed for each visit.
- The worker caches only the identity-free shell and public assets. Downloaded years and visited shared tapes reopen from device storage; new scans, writes and revocation checks require a connection. After a hostname change, sign in and save tapes again on the new origin.

## Evidence on Hand

- `README.md` explains the release-year distinction, CLI and web modes, playlist creation, sharing, and the offline boundary.
- `cmd/spotify-yearly-discoveries/web/index.html` implements the year-specific mixtape, track selection, and private playlist flow.
- `cmd/spotify-yearly-discoveries/server.go` defines the current `TrackInfo` fields returned to the web UI.
- `cmd/spotify-yearly-discoveries/shared_tapes.go` implements share persistence, public rendering data, and owner-only revocation.

## Product Principles

- Make the personal song discoveries the focus.
- Distinguish a song's release year from the year it became popular.
- Keep older-year browsing available without competing with the current-year view.
- Keep playlist changes behind an explicit action.
- Make publishing and revoking a tape explicit, and never expose account details or other years through a shared link.
