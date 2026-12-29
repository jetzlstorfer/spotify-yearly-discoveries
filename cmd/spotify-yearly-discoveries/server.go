package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jetzlstorfer/spotify-yearly-discoveries/internal/randutil"
	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/faq.html
var faqHTML []byte

//go:embed web/tailwind.min.css
var tailwindCSS []byte

//go:embed web/sw.js
var serviceWorkerJS []byte

//go:embed web/manifest.webmanifest
var webManifest []byte

//go:embed web/icon.svg
var appIcon []byte

// TrackInfo holds the song details returned to the UI.
type TrackInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Artists     []string `json:"artists"`
	Album       string   `json:"album"`
	ReleaseDate string   `json:"releaseDate"`
	AlbumArtURL string   `json:"albumArtUrl"`
	SpotifyURL  string   `json:"spotifyUrl"`
	DurationMs  int      `json:"durationMs"`
	Playlist    string   `json:"playlist"`
}

type apiErrorResponse struct {
	Status      int    `json:"status"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	Suggestion  string `json:"suggestion,omitempty"`
	PlaylistURL string `json:"playlistUrl,omitempty"`
}

// sessionEntry is retained as a fallback for tests that inject custom Spotify clients.
type sessionEntry struct {
	client    *spotify.Client
	expiresAt time.Time
}

const (
	sessionCookieName    = "session"
	oauthStateCookieName = "oauth_state"
	sessionMaxAge        = int(functionSessionTTL / time.Second)
	oauthStateMaxAge     = 600
)

var (
	sessions      = map[string]*sessionEntry{}
	mu            sync.Mutex
	functionState *functionStateStore
)

func generateRandom() string {
	return randutil.HexString(16)
}

type functionSessionContextKey struct{}

type functionSessionContext struct {
	id     string
	value  functionSession
	client *spotify.Client
}

func withFunctionSession(next http.Handler) http.Handler {
	if functionState == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var current *functionSessionContext
		if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
			session, err := functionState.loadSession(r.Context(), cookie.Value)
			if err == nil {
				current = &functionSessionContext{
					id: cookie.Value, value: session,
					client: spotify.New(spotifyauth.New().Client(r.Context(), session.Token)),
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				slog.Error("could not load Spotify session", "err", err)
			}
		}
		if current != nil {
			r = r.WithContext(context.WithValue(r.Context(), functionSessionContextKey{}, current))
		}
		next.ServeHTTP(w, r)
		if current == nil {
			return
		}
		token, err := current.client.Token()
		if err != nil {
			slog.Error("could not read refreshed Spotify token", "err", err)
			return
		}
		if token == nil || token.AccessToken == "" {
			slog.Error("Spotify returned an empty refreshed token")
			return
		}
		current.value.Token = token
		current.value.ExpiresAt = time.Now().Add(functionSessionTTL)
		if err := functionState.saveSession(context.WithoutCancel(r.Context()), current.id, current.value); err != nil {
			slog.Error("could not persist refreshed Spotify token", "err", err)
		}
	})
}

func functionSessionFromRequest(r *http.Request) (*functionSessionContext, bool) {
	session, ok := r.Context().Value(functionSessionContextKey{}).(*functionSessionContext)
	return session, ok && session != nil
}

func cleanExpiredSessions() {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	for id, session := range sessions {
		if now.After(session.expiresAt) {
			delete(sessions, id)
		}
	}
}

func getClient(r *http.Request) *spotify.Client {
	if session, ok := functionSessionFromRequest(r); ok {
		return session.client
	}

	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	entry, ok := sessions[cookie.Value]
	if !ok || time.Now().After(entry.expiresAt) {
		delete(sessions, cookie.Value)
		return nil
	}
	return entry.client
}

func buildRedirectURI(r *http.Request) string {
	if uri := os.Getenv("REDIRECT_URI"); uri != "" {
		return uri
	}
	scheme := "https"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	} else if r.TLS == nil {
		scheme = "http"
	}
	return fmt.Sprintf("%s://%s/api/callback", scheme, r.Host)
}

func requestUsesHTTPS(r *http.Request) bool {
	if strings.HasPrefix(os.Getenv("REDIRECT_URI"), "https://") {
		return true
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		return proto == "https"
	}
	return r.TLS != nil
}

func newAuthenticator(r *http.Request) *spotifyauth.Authenticator {
	a := spotifyauth.New(
		spotifyauth.WithRedirectURL(buildRedirectURI(r)),
		spotifyauth.WithScopes(
			spotifyauth.ScopePlaylistReadPrivate,
			spotifyauth.ScopePlaylistModifyPrivate,
			spotifyauth.ScopePlaylistModifyPublic,
			spotifyauth.ScopeUserLibraryRead,
			spotifyauth.ScopeImageUpload,
		),
	)
	return a
}

func newWebMux(onlyLoved bool, cache *resultsCache, sharing *tapeSharing) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", serveIndex)
	mux.HandleFunc("/index.html", serveIndex)
	mux.HandleFunc("/faq", serveFAQ)
	mux.HandleFunc("/faq.html", serveFAQ)
	mux.HandleFunc("/login", handleLogin)
	mux.HandleFunc("/logout", handleLogout)
	mux.HandleFunc("/callback", handleCallback)
	mux.HandleFunc("/api/login", handleLogin)
	mux.HandleFunc("/api/logout", handleLogout)
	mux.HandleFunc("/api/callback", handleCallback)
	mux.HandleFunc("/api/config", serveConfig)
	// Only personalized handlers need to load and refresh encrypted session state.
	mux.Handle("/api/me", withFunctionSession(http.HandlerFunc(serveCurrentUser)))
	mux.Handle("/api/songs", withFunctionSession(makeSongsHandler(onlyLoved, cache)))
	mux.Handle("/api/jobs/{id}", withFunctionSession(http.HandlerFunc(serveDiscoveryJob)))
	mux.Handle("/api/playlists", withFunctionSession(makePlaylistHandler(onlyLoved, cache)))
	mux.HandleFunc("/tailwind.min.css", serveTailwindCSS)
	mux.HandleFunc("/sw.js", serveServiceWorker)
	mux.HandleFunc("/manifest.webmanifest", serveWebManifest)
	mux.HandleFunc("/icon.svg", serveAppIcon)
	if sharing != nil {
		mux.HandleFunc("/t/{id}", sharing.servePage)
		mux.HandleFunc("/api/shared-tapes/{id}", sharing.serveTape)
		mux.Handle("/api/shares", withFunctionSession(http.HandlerFunc(sharing.manageShares)))
		mux.Handle("/api/shares/{id}", withFunctionSession(http.HandlerFunc(sharing.revokeShare)))
	}
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		protected.ServeHTTP(w, r)
	})
}

func serveEmbeddedAsset(w http.ResponseWriter, r *http.Request, contentType string, content []byte, extraHeaders map[string]string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	for key, value := range extraHeaders {
		w.Header().Set(key, value)
	}
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(content); err != nil {
		slog.Error("error writing embedded asset response", "err", err)
	}
}

func serveServiceWorker(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "application/javascript; charset=utf-8", serviceWorkerJS, map[string]string{
		"Service-Worker-Allowed": "/",
	})
}

func serveWebManifest(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "application/manifest+json; charset=utf-8", webManifest, nil)
}

func serveAppIcon(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "image/svg+xml; charset=utf-8", appIcon, nil)
}

func serveTailwindCSS(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "text/css; charset=utf-8", tailwindCSS, map[string]string{
		"Cache-Control": "public, no-cache",
	})
}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	if functionState != nil {
		if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
			if err := functionState.deleteSession(r.Context(), cookie.Value); err != nil {
				slog.Error("could not delete Spotify session", "err", err)
			}
		}
	}
	clearSessionCookie(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func handleLogin(w http.ResponseWriter, r *http.Request) {
	state := generateRandom()
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   requestUsesHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   oauthStateMaxAge,
	})

	auth := newAuthenticator(r)
	http.Redirect(w, r, auth.AuthURL(state), http.StatusFound)
}

func handleCallback(w http.ResponseWriter, r *http.Request) {
	state := r.FormValue("state")
	stateCookie, err := r.Cookie(oauthStateCookieName)
	if err != nil || state == "" || stateCookie.Value != state {
		http.Error(w, "invalid state", http.StatusForbidden)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   requestUsesHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})

	auth := newAuthenticator(r)
	tok, err := auth.Token(r.Context(), state, r)
	if err != nil {
		http.Error(w, "could not get token", http.StatusForbidden)
		slog.Error("token error", "err", err)
		return
	}

	httpClient := spotifyauth.New().Client(r.Context(), tok)
	client := spotify.New(httpClient)

	user, err := client.CurrentUser(r.Context())
	if err != nil {
		http.Error(w, "could not verify Spotify account", http.StatusForbidden)
		slog.Error("current user lookup failed after callback", "err", err)
		return
	}
	sessionID := generateRandom()
	if functionState != nil {
		if err := functionState.saveSession(r.Context(), sessionID, functionSession{
			UserID: user.ID, Token: tok, ExpiresAt: time.Now().Add(functionSessionTTL),
		}); err != nil {
			http.Error(w, "could not persist session", http.StatusInternalServerError)
			slog.Error("session persistence failed", "err", err)
			return
		}
	} else {
		mu.Lock()
		sessions[sessionID] = &sessionEntry{client: client, expiresAt: time.Now().Add(time.Hour)}
		mu.Unlock()
	}

	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: sessionID, Path: "/", HttpOnly: true,
		Secure: requestUsesHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: sessionMaxAge,
	})

	http.Redirect(w, r, "/", http.StatusFound)
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "text/html; charset=utf-8", indexHTML, nil)
}

func serveFAQ(w http.ResponseWriter, r *http.Request) {
	serveEmbeddedAsset(w, r, "text/html; charset=utf-8", faqHTML, nil)
}

// serveConfig returns UI configuration so the frontend does not need
// hard-coded values. START_YEAR can be set via the environment variable
// of the same name; it defaults to 2015.
func serveConfig(w http.ResponseWriter, r *http.Request) {
	type config struct {
		StartYear int `json:"startYear"`
		EndYear   int `json:"endYear"`
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(config{StartYear: configuredStartYear(), EndYear: time.Now().Year()}); err != nil {
		slog.Error("error encoding config response", "err", err)
	}
}

func serveCurrentUser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	client := getClient(r)
	if client == nil {
		clearSessionCookie(w, r)
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Your Spotify session is missing or has expired.", "Log in again to load your tapes.")
		return
	}
	user, err := client.CurrentUser(r.Context())
	if err != nil {
		slog.Error("could not load current Spotify user", "err", err)
		writeAPIError(w, http.StatusBadGateway, "spotify_user_lookup_failed", "Could not verify your Spotify account.", "Try again in a moment.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(struct {
		UserID string `json:"userId"`
	}{UserID: user.ID}); err != nil {
		slog.Error("could not encode Spotify user response", "err", err)
	}
}

func serveDiscoveryJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "This endpoint only supports GET requests.", "Check the scan status from the tape shelf.")
		return
	}
	session, ok := functionSessionFromRequest(r)
	if !ok {
		clearSessionCookie(w, r)
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Your Spotify session is missing or has expired.", "Log in again to check the scan.")
		return
	}
	if functionState == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "jobs_unavailable", "Background discovery scans are unavailable.", "Try again later.")
		return
	}
	job, err := functionState.loadJob(r.Context(), r.PathValue("id"))
	if err != nil || job.UserID != session.value.UserID {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("could not load discovery job", "err", err)
			writeAPIError(w, http.StatusServiceUnavailable, "job_status_unavailable", "Could not read the scan status.", "Try again in a moment.")
			return
		}
		writeAPIError(w, http.StatusNotFound, "job_not_found", "This discovery scan is unavailable.", "Start the year scan again.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(jobResponse(job)); err != nil {
		slog.Error("could not encode discovery job response", "err", err)
	}
}

func configuredStartYear() int {
	startYear := 2015
	if s := os.Getenv("START_YEAR"); s != "" {
		if y, err := strconv.Atoi(s); err == nil && y > 1900 && y <= time.Now().Year() {
			startYear = y
		}
	}
	return startYear
}

type createPlaylistRequest struct {
	Year     int      `json:"year"`
	Name     string   `json:"name"`
	TrackIDs []string `json:"trackIds"`
	// CoverImage is an optional base64-encoded JPEG of the tape, used as the playlist cover.
	CoverImage string `json:"coverImage,omitempty"`
}

type createPlaylistResponse struct {
	Name          string `json:"name"`
	SpotifyURL    string `json:"spotifyUrl"`
	CoverUploaded bool   `json:"coverUploaded"`
	CoverWarning  string `json:"coverWarning,omitempty"`
}

func makePlaylistHandler(onlyLoved bool, cache *resultsCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		client := getClient(r)
		if client == nil {
			clearSessionCookie(w, r)
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Your Spotify session is missing or has expired.", "Log in again and retry creating the playlist.")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "This endpoint only supports POST requests.", "Use the playlist creation form.")
			return
		}

		var input createPlaylistRequest
		if !decodeTapeRequest(w, r, &input) {
			return
		}
		trackIDs, valid := validateTapeSelection(w, input.Year, input.TrackIDs)
		if !valid {
			return
		}
		input.Name = strings.TrimSpace(input.Name)
		if input.Name == "" || len([]rune(input.Name)) > 100 {
			writeAPIError(w, http.StatusBadRequest, "invalid_name", "Playlist names must be between 1 and 100 characters.", "Enter a shorter playlist name.")
			return
		}
		cover, err := decodeCoverImage(input.CoverImage)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_cover", "The tape cover image is not valid.", "Reload the page and try again.")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		currentUser, err := client.CurrentUser(ctx)
		if err != nil {
			var spotifyErr spotify.Error
			if errors.As(err, &spotifyErr) && spotifyErr.Status == http.StatusUnauthorized {
				clearSessionCookie(w, r)
				writeAPIError(w, http.StatusUnauthorized, "spotify_session_expired", "Spotify rejected the saved session with HTTP 401 Unauthorized.", "Log in again to refresh the Spotify access token, then retry.")
				return
			}
			slog.Error("could not get current user for playlist creation", "err", err)
			writeAPIError(w, http.StatusBadGateway, "spotify_user_lookup_failed", "Could not verify your Spotify account.", "Try again in a moment.")
			return
		}

		if !validateDiscoveredSelection(ctx, w, client, cache, onlyLoved, currentUser.ID, input.Year, trackIDs) {
			return
		}

		description := fmt.Sprintf("Yearly discoveries released in %d.", input.Year)
		playlist, err := client.CreatePlaylistForUser(ctx, currentUser.ID, input.Name, description, false, false)
		if err != nil {
			slog.Error("could not create Spotify playlist", "year", input.Year, "err", err)
			writeAPIError(w, http.StatusBadGateway, "playlist_creation_failed", "Spotify could not create the playlist.", "Check your Spotify connection and try again.")
			return
		}
		for start := 0; start < len(trackIDs); start += 100 {
			end := min(start+100, len(trackIDs))
			if _, err := client.AddTracksToPlaylist(ctx, playlist.ID, trackIDs[start:end]...); err != nil {
				slog.Error("playlist created but tracks could not be added", "playlist", playlist.ID, "err", err)
				writeAPIPlaylistError(w, http.StatusBadGateway, "playlist_tracks_failed", "Spotify created the playlist, but could not add all selected songs.", "Open the new playlist to inspect it. Creating another playlist will not repair this one.", playlist.ExternalURLs["spotify"])
				return
			}
		}

		var coverWarning string
		if cover != nil {
			coverWarning = uploadPlaylistCover(ctx, client, playlist.ID, cover)
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(createPlaylistResponse{
			Name:          playlist.Name,
			SpotifyURL:    playlist.ExternalURLs["spotify"],
			CoverUploaded: cover != nil && coverWarning == "",
			CoverWarning:  coverWarning,
		}); err != nil {
			slog.Error("error encoding playlist response", "err", err)
		}
	}
}

func decodeTapeRequest(w http.ResponseWriter, r *http.Request, input any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "The request is not valid JSON.", "Reload the page and try again.")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "The request must contain a single JSON object.", "Reload the page and try again.")
		return false
	}
	return true
}

func validTrackID(id string) bool {
	if len(id) != 22 {
		return false
	}
	for _, char := range id {
		isLetter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
		isDigit := char >= '0' && char <= '9'
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func validateTapeSelection(w http.ResponseWriter, year int, selected []string) ([]spotify.ID, bool) {
	if year < configuredStartYear() || year > time.Now().Year() {
		writeAPIError(w, http.StatusBadRequest, "invalid_year", "The requested year is outside the configured range.", "Choose a year shown in the tape selector.")
		return nil, false
	}
	if len(selected) == 0 || len(selected) > 5000 {
		writeAPIError(w, http.StatusBadRequest, "invalid_tracks", "Select between 1 and 5000 songs.", "Choose at least one song and try again.")
		return nil, false
	}
	seen := make(map[string]bool, len(selected))
	ids := make([]spotify.ID, 0, len(selected))
	for _, id := range selected {
		if !validTrackID(id) || seen[id] {
			writeAPIError(w, http.StatusBadRequest, "invalid_tracks", "Selected songs must have valid, unique Spotify IDs.", "Reload the year and select songs again.")
			return nil, false
		}
		seen[id] = true
		ids = append(ids, spotify.ID(id))
	}
	return ids, true
}

func validateDiscoveredSelection(ctx context.Context, w http.ResponseWriter, client *spotify.Client, cache *resultsCache, onlyLoved bool, userID string, year int, ids []spotify.ID) bool {
	yr := strconv.Itoa(year)
	discovered, ok := cache.get(userID + ":" + yr)
	if !ok && functionState != nil {
		var err error
		discovered, err = functionState.loadDiscoveries(ctx, userID, year, onlyLoved)
		if err == nil {
			cache.set(userID+":"+yr, discovered, time.Hour)
			ok = true
		} else if !errors.Is(err, os.ErrNotExist) {
			slog.Error("could not load durable discovery result", "year", year, "err", err)
			writeAPIError(w, http.StatusServiceUnavailable, "discovery_cache_unavailable", "Could not verify the selected songs.", "Reload this year's discoveries and try again.")
			return false
		}
	}
	if !ok {
		if functionState != nil {
			writeAPIError(w, http.StatusConflict, "discovery_scan_required", "This year's discovery scan is missing or expired.", "Load the year again, wait for the scan to finish, and retry.")
			return false
		}
		playlists := fetchPlaylistsForYear(ctx, client, yr, userID, "")
		discovered = getDiscoveredTracksWithDetails(ctx, client, playlists, yr, onlyLoved)
	}
	allowed := make(map[string]bool, len(discovered))
	for _, track := range discovered {
		allowed[track.ID] = true
	}
	for _, id := range ids {
		if !allowed[string(id)] {
			writeAPIError(w, http.StatusBadRequest, "track_not_in_discoveries", "One or more selected songs are not in this year's discoveries.", "Reload the year and select songs from its tracklist.")
			return false
		}
	}
	return true
}

func writeAPIPlaylistError(w http.ResponseWriter, status int, code, message, suggestion, playlistURL string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(apiErrorResponse{
		Status:      status,
		Code:        code,
		Message:     message,
		Suggestion:  suggestion,
		PlaylistURL: playlistURL,
	}); err != nil {
		slog.Error("error encoding API error response", "err", err)
	}
}

func writeAPIError(w http.ResponseWriter, status int, code, message, suggestion string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(apiErrorResponse{
		Status:     status,
		Code:       code,
		Message:    message,
		Suggestion: suggestion,
	}); err != nil {
		slog.Error("error encoding API error response", "err", err)
	}
}

// clearSessionCookie removes the browser session cookie so the next request
// must complete the Spotify login flow again.
func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   requestUsesHTTPS(r),
		MaxAge:   -1,
		SameSite: http.SameSiteLaxMode,
	})
}

// resultsCache is a simple TTL-based in-memory cache for /api/songs results,
// keyed by "<userID>:<year>". This avoids repeated full Spotify API scans when
// a user clicks the same year button multiple times.
type cacheEntry struct {
	tracks    []TrackInfo
	expiresAt time.Time
}

type resultsCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
}

func newResultsCache() *resultsCache {
	c := &resultsCache{entries: make(map[string]*cacheEntry)}
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			c.purge()
		}
	}()
	return c
}

func (c *resultsCache) get(key string) ([]TrackInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expiresAt) {
		delete(c.entries, key)
		return nil, false
	}
	return e.tracks, true
}

func (c *resultsCache) set(key string, tracks []TrackInfo, ttl time.Duration) {
	if len(tracks) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = &cacheEntry{tracks: tracks, expiresAt: time.Now().Add(ttl)}
}

func (c *resultsCache) purge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
}

func makeSongsHandler(onlyLoved bool, cache *resultsCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		client := getClient(r)
		if client == nil {
			clearSessionCookie(w, r)
			writeAPIError(
				w,
				http.StatusUnauthorized,
				"unauthorized",
				"Your Spotify session is missing or has expired.",
				"Log in again and retry loading the year.",
			)
			return
		}

		if r.Method != http.MethodGet {
			writeAPIError(
				w,
				http.StatusMethodNotAllowed,
				"method_not_allowed",
				"This endpoint only supports GET requests.",
				"Reload the page and try again from the year buttons.",
			)
			return
		}
		yr := r.URL.Query().Get("year")
		if yr == "" {
			writeAPIError(
				w,
				http.StatusBadRequest,
				"missing_year",
				"The year parameter is required.",
				"Choose a year in the UI and try again.",
			)
			return
		}
		year, err := strconv.Atoi(yr)
		if err != nil || year < configuredStartYear() || year > time.Now().Year() {
			writeAPIError(w, http.StatusBadRequest, "invalid_year", "The requested year is outside the configured range.", "Choose a year shown in the tape selector.")
			return
		}

		// Impose a per-request deadline so a slow Spotify API cannot block
		// the handler goroutine indefinitely.
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()

		currentUser, err := client.CurrentUser(ctx)
		if err != nil {
			var spotifyErr spotify.Error
			if errors.As(err, &spotifyErr) && spotifyErr.Status == http.StatusUnauthorized {
				clearSessionCookie(w, r)
				writeAPIError(
					w,
					http.StatusUnauthorized,
					"spotify_session_expired",
					"Spotify rejected the saved session with HTTP 401 Unauthorized.",
					"Log in again to refresh the Spotify access token, then retry.",
				)
				slog.Warn("spotify session expired", "status", spotifyErr.Status, "err", err)
				return
			}

			writeAPIError(
				w,
				http.StatusInternalServerError,
				"spotify_user_lookup_failed",
				"Could not load your Spotify account details.",
				"Try again in a moment. If it keeps failing, check the server logs and Spotify app configuration.",
			)
			slog.Error("could not get current user", "err", err)
			return
		}

		cacheKey := currentUser.ID + ":" + yr
		if cached, ok := cache.get(cacheKey); ok && len(cached) > 0 {
			slog.Info("serving songs from cache", "user", currentUser.ID, "year", yr)
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(cached); err != nil {
				slog.Error("error encoding cached response", "err", err)
			}
			return
		}
		if functionState != nil {
			if cached, err := functionState.loadDiscoveries(ctx, currentUser.ID, year, onlyLoved); err == nil {
				cache.set(cacheKey, cached, time.Hour)
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(cached); err != nil {
					slog.Error("error encoding durable cached response", "err", err)
				}
				return
			} else if !errors.Is(err, os.ErrNotExist) {
				slog.Error("could not load durable discovery cache", "year", year, "err", err)
				writeAPIError(w, http.StatusServiceUnavailable, "discovery_cache_unavailable", "Could not read the saved discovery tape.", "Try again in a moment.")
				return
			}
			session, ok := functionSessionFromRequest(r)
			if !ok {
				writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Your Spotify session is missing or has expired.", "Log in again and retry loading the year.")
				return
			}
			job, err := functionState.enqueueDiscovery(ctx, currentUser.ID, session.id, year)
			if err != nil {
				slog.Error("could not enqueue Spotify discovery scan", "year", year, "err", err)
				writeAPIError(w, http.StatusServiceUnavailable, "discovery_queue_unavailable", "Could not start the discovery scan.", "Try again in a moment.")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			if err := json.NewEncoder(w).Encode(jobResponse(job)); err != nil {
				slog.Error("error encoding queued discovery response", "err", err)
			}
			return
		}

		playlists := fetchPlaylistsForYear(ctx, client, yr, currentUser.ID, "")
		tracks := getDiscoveredTracksWithDetails(ctx, client, playlists, yr, onlyLoved)

		cache.set(cacheKey, tracks, 10*time.Minute)

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(tracks); err != nil {
			slog.Error("error encoding response", "err", err)
		}
	}
}

// getDiscoveredTracksWithDetails scans playlists for tracks released in the given year
// and returns full track details (including only saved tracks when onlyLoved is true).
// Playlists with more than 100 tracks are fully paginated.
func getDiscoveredTracksWithDetails(ctx context.Context, client *spotify.Client, playlists []spotify.SimplePlaylist, yr string, onlyLoved bool) []TrackInfo {
	seen := make(map[spotify.ID]bool)
	result := []TrackInfo{}

	type pending struct {
		id   spotify.ID
		info TrackInfo
	}

	const batchSize = 50
	var fromYear int

	for _, playlist := range playlists {
		var offset int

		for {
			page, err := client.GetPlaylistItems(ctx, playlist.ID, spotify.Limit(pageLimit), spotify.Offset(offset))
			if err != nil {
				slog.ErrorContext(ctx, "couldn't get tracks for playlist", "playlist", playlist.Name, "err", err)
				break
			}
			slog.InfoContext(ctx, "read playlist page", "playlist", playlist.Name, "offset", offset, "items", len(page.Items), "total", page.Total)

			var batch []pending

			flush := func() {
				if len(batch) == 0 {
					return
				}
				ids := make([]spotify.ID, len(batch))
				for i, p := range batch {
					ids[i] = p.id
				}
				isAdded, err := client.UserHasTracks(ctx, ids...)
				if err != nil {
					slog.ErrorContext(ctx, "couldn't check library status", "err", err)
					for _, p := range batch {
						if !seen[p.id] {
							seen[p.id] = true
							result = append(result, p.info)
						}
					}
					batch = nil
					return
				}
				for i, added := range isAdded {
					if added || !onlyLoved {
						if !seen[batch[i].id] {
							seen[batch[i].id] = true
							result = append(result, batch[i].info)
						}
					}
				}
				batch = nil
			}

			for _, item := range page.Items {
				// Use HasPrefix so "2025" matches "2025-03-15" but not a date
				// that merely contains "2025" as a substring elsewhere.
				if !trackIsFromYear(item, yr) {
					continue
				}

				artists := make([]string, len(item.Track.Track.Artists))
				for i, a := range item.Track.Track.Artists {
					artists[i] = a.Name
				}

				artURL := ""
				if len(item.Track.Track.Album.Images) > 0 {
					artURL = item.Track.Track.Album.Images[0].URL
				}

				info := TrackInfo{
					ID:          string(item.Track.Track.ID),
					Name:        item.Track.Track.Name,
					Artists:     artists,
					Album:       item.Track.Track.Album.Name,
					ReleaseDate: item.Track.Track.Album.ReleaseDate,
					AlbumArtURL: artURL,
					SpotifyURL:  item.Track.Track.ExternalURLs["spotify"],
					DurationMs:  int(item.Track.Track.Duration),
					Playlist:    playlist.Name,
				}

				batch = append(batch, pending{id: item.Track.Track.ID, info: info})
				fromYear++
				if len(batch) >= batchSize {
					flush()
				}
			}
			flush()

			offset += pageLimit
			if page.Next == "" {
				break
			}
		}
	}

	slog.InfoContext(ctx, "scanned playlists for year", "year", yr, "playlists", len(playlists), "releasedInYear", fromYear, "kept", len(result), "onlyLoved", onlyLoved)
	return result
}
