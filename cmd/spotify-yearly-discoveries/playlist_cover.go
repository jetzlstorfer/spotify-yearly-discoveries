package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/jpeg"
	"log/slog"
	"net/http"

	"github.com/zmb3/spotify/v2"
)

const (
	// Spotify limits the base64 request body to 256 KB, so raw JPEG bytes are capped at 3/4 of that.
	maxCoverJPEGBytes = 192 * 1024
	minCoverSize      = 200
	maxCoverSize      = 1024
)

var errInvalidCover = errors.New("cover image must be a square JPEG between 200 and 1024 pixels and at most 192 KB")

// decodeCoverImage validates the base64 JPEG sent by the web UI and returns the raw bytes.
// An empty value means no cover image was requested.
func decodeCoverImage(encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxCoverJPEGBytes) {
		return nil, errInvalidCover
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > maxCoverJPEGBytes {
		return nil, errInvalidCover
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width != config.Height || config.Width < minCoverSize || config.Width > maxCoverSize {
		return nil, errInvalidCover
	}
	return raw, nil
}

// uploadPlaylistCover sets the playlist cover and returns a user-facing warning when Spotify rejects it.
// The playlist itself already exists, so a cover failure never fails the request.
func uploadPlaylistCover(ctx context.Context, client *spotify.Client, playlistID spotify.ID, cover []byte) string {
	err := client.SetPlaylistImage(ctx, playlistID, bytes.NewReader(cover))
	if err == nil {
		return ""
	}
	slog.Warn("playlist created but cover art could not be uploaded", "playlist", playlistID, "err", err)
	var spotifyErr spotify.Error
	if errors.As(err, &spotifyErr) && (spotifyErr.Status == http.StatusUnauthorized || spotifyErr.Status == http.StatusForbidden) {
		return "The playlist was created without cover art because Spotify has not granted image upload permission. Log out and log in again to allow it next time."
	}
	return "The playlist was created, but Spotify could not set the tape cover art."
}
