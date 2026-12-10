package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// Shared tapes store the owner's selection, never song metadata or OAuth tokens.
type sharedTape struct {
	Version   int          `json:"version"`
	ID        string       `json:"id"`
	Owner     string       `json:"owner"`
	Year      int          `json:"year"`
	TrackIDs  []spotify.ID `json:"trackIds"`
	CreatedAt time.Time    `json:"createdAt"`
}

type sharedTapeStore interface {
	create(context.Context, string, int, []spotify.ID) (sharedTape, error)
	get(context.Context, string) (sharedTape, error)
	list(context.Context, string) ([]sharedTape, error)
	revoke(context.Context, string, string) error
}

func newSharedTape(owner string, year int, ids []spotify.ID) sharedTape {
	return sharedTape{Version: 1, ID: generateRandom(), Owner: owner, Year: year, TrackIDs: slices.Clone(ids), CreatedAt: time.Now().UTC()}
}

type tapeStore struct {
	directory string
	mu        sync.RWMutex
}

func newTapeStore(directory string) (*tapeStore, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	return &tapeStore{directory: directory}, nil
}

func tapeOwner(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return hex.EncodeToString(sum[:])
}

func validShareID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *tapeStore) create(_ context.Context, owner string, year int, ids []spotify.ID) (sharedTape, error) {
	tape := newSharedTape(owner, year, ids)
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.CreateTemp(s.directory, ".tape-*.tmp")
	if err != nil {
		return sharedTape{}, err
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("could not remove shared tape staging file", "err", err)
		}
	}()
	writeErr := json.NewEncoder(file).Encode(tape)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return sharedTape{}, err
	}
	if err := os.Rename(file.Name(), filepath.Join(s.directory, tape.ID+".json")); err != nil {
		return sharedTape{}, err
	}
	return tape, nil
}

func (s *tapeStore) read(id string) (sharedTape, error) {
	if !validShareID(id) {
		return sharedTape{}, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(s.directory, id+".json"))
	if err != nil {
		return sharedTape{}, err
	}
	return decodeSharedTape(id, data)
}

func decodeSharedTape(id string, data []byte) (sharedTape, error) {
	var tape sharedTape
	if err := json.Unmarshal(data, &tape); err != nil {
		return sharedTape{}, err
	}
	if tape.Version != 1 || tape.ID != id || len(tape.Owner) != 64 || tape.Year <= 1900 || len(tape.TrackIDs) == 0 || len(tape.TrackIDs) > 5000 || tape.CreatedAt.IsZero() {
		return sharedTape{}, errors.New("invalid shared tape record")
	}
	for _, trackID := range tape.TrackIDs {
		if !validTrackID(string(trackID)) {
			return sharedTape{}, errors.New("invalid shared tape track ID")
		}
	}
	return tape, nil
}

func (s *tapeStore) get(_ context.Context, id string) (sharedTape, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.read(id)
}

func (s *tapeStore) list(_ context.Context, owner string) ([]sharedTape, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, err
	}
	tapes := []sharedTape{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		tape, err := s.read(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		if tape.Owner == owner {
			tapes = append(tapes, tape)
		}
	}
	slices.SortFunc(tapes, func(a, b sharedTape) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return tapes, nil
}

func (s *tapeStore) revoke(_ context.Context, id, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tape, err := s.read(id)
	if err != nil {
		return err
	}
	if tape.Owner != owner {
		return os.ErrNotExist
	}
	return os.Remove(filepath.Join(s.directory, id+".json"))
}

type tapeSharing struct {
	store       sharedTapeStore
	catalog     *spotify.Client
	discoveries *resultsCache
	onlyLoved   bool
}

type shareSummary struct {
	ID         string    `json:"id"`
	Year       int       `json:"year"`
	TrackCount int       `json:"trackCount"`
	Path       string    `json:"path"`
	CreatedAt  time.Time `json:"createdAt"`
}

func summarizeShare(tape sharedTape) shareSummary {
	return shareSummary{ID: tape.ID, Year: tape.Year, TrackCount: len(tape.TrackIDs), Path: "/t/" + tape.ID, CreatedAt: tape.CreatedAt}
}

func newCatalogClient() *spotify.Client {
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Timeout: 15 * time.Second})
	config := clientcredentials.Config{
		ClientID: os.Getenv("SPOTIFY_ID"), ClientSecret: os.Getenv("SPOTIFY_SECRET"), TokenURL: spotifyauth.TokenURL,
	}
	client := config.Client(ctx)
	client.Timeout = 15 * time.Second
	return spotify.New(client)
}

func shareResponseHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
}

func writeShareJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("could not write shared tape response", "err", err)
	}
}

func shareLookupError(w http.ResponseWriter, err error) {
	if errors.Is(err, os.ErrNotExist) {
		writeAPIError(w, http.StatusNotFound, "share_not_found", "This shared tape is unavailable or has been revoked.", "Ask its owner for a new link.")
		return
	}
	shareStoreError(w, err)
}

func shareStoreError(w http.ResponseWriter, err error) {
	slog.Error("shared tape storage failed", "err", err)
	writeAPIError(w, http.StatusInternalServerError, "share_storage_failed", "Shared tape storage is unavailable.", "Try again later. Your selection has not changed.")
}

func shareUser(ctx context.Context, w http.ResponseWriter, r *http.Request) (*spotify.Client, string, bool) {
	client := getClient(r)
	if client == nil {
		clearSessionCookie(w, r)
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Sign in to manage your shared tapes.", "Log in again and retry.")
		return nil, "", false
	}
	user, err := client.CurrentUser(ctx)
	if err != nil {
		var apiError spotify.Error
		if errors.As(err, &apiError) && apiError.Status == http.StatusUnauthorized {
			clearSessionCookie(w, r)
			writeAPIError(w, http.StatusUnauthorized, "spotify_session_expired", "Your Spotify session has expired.", "Log in again to manage shared tapes.")
			return nil, "", false
		}
		slog.Error("could not verify shared tape owner", "err", err)
		writeAPIError(w, http.StatusBadGateway, "spotify_user_lookup_failed", "Could not verify your Spotify account.", "Try again in a moment.")
		return nil, "", false
	}
	if user.ID == "" {
		slog.Error("Spotify returned an empty user ID")
		writeAPIError(w, http.StatusBadGateway, "spotify_user_lookup_failed", "Could not verify your Spotify account.", "Try again in a moment.")
		return nil, "", false
	}
	return client, user.ID, true
}

func (s *tapeSharing) manageShares(w http.ResponseWriter, r *http.Request) {
	shareResponseHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use GET to list tapes or POST to share one.", "Use the shared tape controls.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	client, userID, ok := shareUser(ctx, w, r)
	if !ok {
		return
	}
	owner := tapeOwner(userID)
	if r.Method == http.MethodGet {
		tapes, err := s.store.list(ctx, owner)
		if err != nil {
			shareStoreError(w, err)
			return
		}
		summaries := make([]shareSummary, 0, len(tapes))
		for _, tape := range tapes {
			summaries = append(summaries, summarizeShare(tape))
		}
		writeShareJSON(w, http.StatusOK, summaries)
		return
	}
	var input struct {
		Year     int      `json:"year"`
		TrackIDs []string `json:"trackIds"`
		Consent  bool     `json:"consent"`
	}
	if !decodeTapeRequest(w, r, &input) {
		return
	}
	if !input.Consent {
		writeAPIError(w, http.StatusBadRequest, "share_consent_required", "Confirm that anyone with the link may view these selected songs.", "Review the sharing confirmation before publishing.")
		return
	}
	ids, valid := validateTapeSelection(w, input.Year, input.TrackIDs)
	if !valid || !validateDiscoveredSelection(ctx, w, client, s.discoveries, s.onlyLoved, userID, input.Year, ids) {
		return
	}
	tape, err := s.store.create(ctx, owner, input.Year, ids)
	if err != nil {
		shareStoreError(w, err)
		return
	}
	writeShareJSON(w, http.StatusCreated, summarizeShare(tape))
}

func (s *tapeSharing) revokeShare(w http.ResponseWriter, r *http.Request) {
	shareResponseHeaders(w)
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", "DELETE")
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use DELETE to revoke a shared tape.", "Use Manage shared tapes.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	_, userID, ok := shareUser(ctx, w, r)
	if !ok {
		return
	}
	if err := s.store.revoke(ctx, r.PathValue("id"), tapeOwner(userID)); err != nil {
		shareLookupError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *tapeSharing) servePage(w http.ResponseWriter, r *http.Request) {
	shareResponseHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !validShareID(r.PathValue("id")) {
		http.NotFound(w, r)
		return
	}
	// The HTML is identity-free; only the separate read-only API resolves a link.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method != http.MethodHead {
		if _, err := w.Write(indexHTML); err != nil {
			slog.Error("could not write shared tape page", "err", err)
		}
	}
}

func (s *tapeSharing) serveTape(w http.ResponseWriter, r *http.Request) {
	shareResponseHeaders(w)
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "This shared tape is read-only.", "Open the shared tape link to view it.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	tape, err := s.store.get(ctx, r.PathValue("id"))
	if err != nil {
		shareLookupError(w, err)
		return
	}
	tracks := make([]TrackInfo, 0, len(tape.TrackIDs))
	unavailable := 0
	for start := 0; start < len(tape.TrackIDs); start += 50 {
		ids := tape.TrackIDs[start:min(start+50, len(tape.TrackIDs))]
		batch, err := s.catalog.GetTracks(ctx, ids)
		if err != nil || len(batch) != len(ids) {
			slog.Error("could not refresh shared tape metadata", "err", err, "expected", len(ids), "received", len(batch))
			writeAPIError(w, http.StatusBadGateway, "share_catalog_unavailable", "Spotify song details are temporarily unavailable.", "Try again later. The share link has not been revoked.")
			return
		}
		for i, track := range batch {
			info := TrackInfo{ID: string(ids[i]), Name: "Unavailable on Spotify", Artists: []string{}, SpotifyURL: fmt.Sprintf("https://open.spotify.com/track/%s", ids[i])}
			if track == nil {
				unavailable++
			} else {
				info.Name, info.Album, info.ReleaseDate = track.Name, track.Album.Name, track.Album.ReleaseDate
				info.DurationMs = int(track.Duration)
				for _, artist := range track.Artists {
					info.Artists = append(info.Artists, artist.Name)
				}
				if len(track.Album.Images) > 0 {
					info.AlbumArtURL = track.Album.Images[0].URL
				}
			}
			tracks = append(tracks, info)
		}
	}
	// A revocation during a Spotify request must not publish the fetched result.
	if _, err := s.store.get(ctx, tape.ID); err != nil {
		shareLookupError(w, err)
		return
	}
	writeShareJSON(w, http.StatusOK, struct {
		Year        int         `json:"year"`
		EndYear     int         `json:"endYear"`
		Tracks      []TrackInfo `json:"tracks"`
		Unavailable int         `json:"unavailable"`
	}{Year: tape.Year, EndYear: time.Now().Year(), Tracks: tracks, Unavailable: unavailable})
}
