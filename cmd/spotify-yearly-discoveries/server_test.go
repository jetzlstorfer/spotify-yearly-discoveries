package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zmb3/spotify/v2"
)

func TestServeConfig(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	w := httptest.NewRecorder()

	serveConfig(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}

	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	var cfg struct {
		StartYear int `json:"startYear"`
		EndYear   int `json:"endYear"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
		t.Fatalf("failed to decode response body: %v", err)
	}

	if cfg.StartYear != 2015 {
		t.Errorf("startYear = %d, want 2015", cfg.StartYear)
	}
	if cfg.EndYear != time.Now().Year() {
		t.Errorf("endYear = %d, want %d", cfg.EndYear, time.Now().Year())
	}
}

func TestServeConfig_StartYearEnv(t *testing.T) {
	t.Setenv("START_YEAR", "2018")

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	w := httptest.NewRecorder()

	serveConfig(w, req)

	var cfg struct {
		StartYear int `json:"startYear"`
		EndYear   int `json:"endYear"`
	}
	if err := json.NewDecoder(w.Result().Body).Decode(&cfg); err != nil {
		t.Fatalf("failed to decode response body: %v", err)
	}
	if cfg.StartYear != 2018 {
		t.Errorf("startYear = %d, want 2018", cfg.StartYear)
	}
}

func TestServeConfig_StartYearEnv_Invalid(t *testing.T) {
	// Non-numeric and out-of-range values should fall back to the default.
	for _, bad := range []string{"not-a-year", "1800", "99999"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("START_YEAR", bad)

			req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
			w := httptest.NewRecorder()
			serveConfig(w, req)

			var cfg struct {
				StartYear int `json:"startYear"`
			}
			if err := json.NewDecoder(w.Result().Body).Decode(&cfg); err != nil {
				t.Fatalf("failed to decode response body: %v", err)
			}
			if cfg.StartYear != 2015 {
				t.Errorf("bad START_YEAR %q: startYear = %d, want 2015", bad, cfg.StartYear)
			}
		})
	}
}

func TestServeIndex_NoSession(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()

	serveIndex(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected redirect 302, got %d", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Errorf("Location = %q, want %q", loc, "/login")
	}
	if cacheControl := resp.Header.Get("Cache-Control"); cacheControl != "private, no-store" {
		t.Errorf("Cache-Control = %q, want %q", cacheControl, "private, no-store")
	}
}

func TestPWAAssetRoutes(t *testing.T) {
	mux := newWebMux(true, &resultsCache{entries: make(map[string]*cacheEntry)}, nil)
	tests := []struct {
		path        string
		contentType string
		contains    string
	}{
		{path: "/sw.js", contentType: "application/javascript; charset=utf-8", contains: "yearly-discoveries-shell-v1"},
		{path: "/manifest.webmanifest", contentType: "application/manifest+json; charset=utf-8", contains: "Yearly Discoveries Mixtape"},
		{path: "/icon.svg", contentType: "image/svg+xml; charset=utf-8", contains: "<svg"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
			if got := w.Header().Get("Content-Type"); got != test.contentType {
				t.Errorf("Content-Type = %q, want %q", got, test.contentType)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want %q", got, "no-store")
			}
			if !strings.Contains(w.Body.String(), test.contains) {
				t.Errorf("body does not contain %q", test.contains)
			}
		})
	}
}

func TestPWAAssetsRejectUnsupportedMethods(t *testing.T) {
	mux := newWebMux(true, &resultsCache{entries: make(map[string]*cacheEntry)}, nil)
	req := httptest.NewRequest(http.MethodPost, "/sw.js", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
	if got := w.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q, want %q", got, "GET, HEAD")
	}
}

func TestMakeSongsHandler_NoSession(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/songs?year=2024", nil)
	w := httptest.NewRecorder()

	handler := makeSongsHandler(true, newResultsCache())
	handler(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401 for missing session, got %d", w.Code)
	}

	if ct := w.Result().Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	var resp apiErrorResponse
	if err := json.NewDecoder(w.Result().Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	if resp.Code != "unauthorized" {
		t.Errorf("code = %q, want %q", resp.Code, "unauthorized")
	}
	if resp.Status != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", resp.Status, http.StatusUnauthorized)
	}
	if resp.Message == "" {
		t.Error("expected non-empty error message")
	}

	foundExpiredSessionCookie := false
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == "session" && cookie.MaxAge == -1 {
			foundExpiredSessionCookie = true
			break
		}
	}
	if !foundExpiredSessionCookie {
		t.Error("expected session cookie to be cleared")
	}
}

func TestMakeSongsHandler_MethodNotAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/songs?year=2024", nil)
	w := httptest.NewRecorder()

	// Add a valid session so we get past the auth check
	sessionID := generateRandom()
	mu.Lock()
	sessions[sessionID] = &sessionEntry{
		client:    spotify.New(http.DefaultClient),
		expiresAt: time.Now().Add(time.Hour),
	}
	mu.Unlock()
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})

	handler := makeSongsHandler(true, newResultsCache())
	handler(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected status 405 for POST, got %d", w.Code)
	}

	var resp apiErrorResponse
	if err := json.NewDecoder(w.Result().Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if resp.Code != "method_not_allowed" {
		t.Errorf("code = %q, want %q", resp.Code, "method_not_allowed")
	}

	mu.Lock()
	delete(sessions, sessionID)
	mu.Unlock()
}

func TestMakeSongsHandler_MissingYear(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/songs", nil)
	w := httptest.NewRecorder()

	sessionID := generateRandom()
	mu.Lock()
	sessions[sessionID] = &sessionEntry{
		client:    spotify.New(http.DefaultClient),
		expiresAt: time.Now().Add(time.Hour),
	}
	mu.Unlock()
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})

	handler := makeSongsHandler(true, newResultsCache())
	handler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400 for missing year, got %d", w.Code)
	}

	var resp apiErrorResponse
	if err := json.NewDecoder(w.Result().Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if resp.Code != "missing_year" {
		t.Errorf("code = %q, want %q", resp.Code, "missing_year")
	}

	mu.Lock()
	delete(sessions, sessionID)
	mu.Unlock()
}

func TestMakePlaylistHandler_RejectsInvalidRequests(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	year := time.Now().Year()
	tests := []struct {
		name string
		body string
		code string
	}{
		{name: "invalid JSON", body: "{", code: "invalid_request"},
		{name: "year outside configured range", body: `{"year":1900,"name":"Mix","trackIds":["1234567890123456789012"]}`, code: "invalid_year"},
		{name: "blank name", body: fmt.Sprintf(`{"year":%d,"name":" ","trackIds":["1234567890123456789012"]}`, year), code: "invalid_name"},
		{name: "no selected tracks", body: fmt.Sprintf(`{"year":%d,"name":"Mix","trackIds":[]}`, year), code: "invalid_tracks"},
		{name: "invalid track ID", body: fmt.Sprintf(`{"year":%d,"name":"Mix","trackIds":["not-a-spotify-id"]}`, year), code: "invalid_tracks"},
		{name: "duplicate track ID", body: fmt.Sprintf(`{"year":%d,"name":"Mix","trackIds":["1234567890123456789012","1234567890123456789012"]}`, year), code: "invalid_tracks"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionID := addTestSession(t, spotify.New(http.DefaultClient))
			req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewBufferString(tt.body))
			req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})
			w := httptest.NewRecorder()

			makePlaylistHandler(true, newResultsCache())(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body: %s", w.Code, http.StatusBadRequest, w.Body.String())
			}
			var resp apiErrorResponse
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Code != tt.code {
				t.Errorf("code = %q, want %q", resp.Code, tt.code)
			}
		})
	}
}

func TestMakePlaylistHandler_CreatesPrivatePlaylistWithDiscoveredTracks(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	year := time.Now().Year()
	trackID := "1234567890123456789012"
	var created struct {
		Name          string `json:"name"`
		Public        bool   `json:"public"`
		Collaborative bool   `json:"collaborative"`
	}
	var added []string
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		var status int
		var body string
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/v1/me":
			status, body = http.StatusOK, `{"id":"test-user"}`
		case req.Method == http.MethodPost && req.URL.Path == "/v1/users/test-user/playlists":
			status = http.StatusCreated
			if err := json.NewDecoder(req.Body).Decode(&created); err != nil {
				return nil, err
			}
			body = `{"id":"playlist123","name":"Year discoveries","external_urls":{"spotify":"https://open.spotify.com/playlist/playlist123"}}`
		case req.Method == http.MethodPost && req.URL.Path == "/v1/playlists/playlist123/tracks":
			status = http.StatusCreated
			var payload struct {
				URIs []string `json:"uris"`
			}
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
				return nil, err
			}
			added = payload.URIs
			body = `{"snapshot_id":"snapshot"}`
		default:
			return nil, fmt.Errorf("unexpected Spotify request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(body)),
			Request:    req,
		}, nil
	})
	client := spotify.New(&http.Client{Transport: transport})
	sessionID := addTestSession(t, client)
	cache := newResultsCache()
	cache.set("test-user:"+strconv.Itoa(year), []TrackInfo{{ID: trackID}}, time.Minute)

	req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewBufferString(fmt.Sprintf(
		`{"year":%d,"name":"Year discoveries","trackIds":["%s"]}`, year, trackID,
	)))
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})
	w := httptest.NewRecorder()
	makePlaylistHandler(true, cache)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", w.Code, http.StatusOK, w.Body.String())
	}
	if created.Name != "Year discoveries" || created.Public || created.Collaborative {
		t.Errorf("playlist creation payload = %+v, want named private non-collaborative playlist", created)
	}
	if len(added) != 1 || added[0] != "spotify:track:"+trackID {
		t.Errorf("added tracks = %v, want selected track only", added)
	}
	var resp createPlaylistResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.SpotifyURL != "https://open.spotify.com/playlist/playlist123" {
		t.Errorf("spotifyUrl = %q, want playlist URL", resp.SpotifyURL)
	}
}

func TestMakePlaylistHandler_RejectsTrackOutsideDiscoveries(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	year := time.Now().Year()
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/v1/me" {
			return nil, fmt.Errorf("unexpected Spotify request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(`{"id":"test-user"}`)),
			Request:    req,
		}, nil
	})
	sessionID := addTestSession(t, spotify.New(&http.Client{Transport: transport}))
	cache := newResultsCache()
	cache.set("test-user:"+strconv.Itoa(year), []TrackInfo{{ID: "2234567890123456789012"}}, time.Minute)

	req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewBufferString(fmt.Sprintf(
		`{"year":%d,"name":"Year discoveries","trackIds":["1234567890123456789012"]}`, year,
	)))
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})
	w := httptest.NewRecorder()
	makePlaylistHandler(true, cache)(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", w.Code, http.StatusBadRequest, w.Body.String())
	}
	var resp apiErrorResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Code != "track_not_in_discoveries" {
		t.Errorf("code = %q, want %q", resp.Code, "track_not_in_discoveries")
	}
}

func TestMakePlaylistHandler_BatchingAndPartialFailure(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	for _, failSecondBatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail_second_batch_%t", failSecondBatch), func(t *testing.T) {
			year := time.Now().Year()
			var batches [][]string
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/v1/me":
					return testSpotifyResponse(req, http.StatusOK, `{"id":"owner"}`), nil
				case "/v1/users/owner/playlists":
					return testSpotifyResponse(req, http.StatusCreated, `{"id":"created","name":"Mix","external_urls":{"spotify":"https://open.spotify.com/playlist/created"}}`), nil
				case "/v1/playlists/created/tracks":
					var payload struct {
						URIs []string `json:"uris"`
					}
					if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
						return nil, err
					}
					batches = append(batches, payload.URIs)
					if failSecondBatch && len(batches) == 2 {
						return testSpotifyResponse(req, http.StatusBadGateway, `{"error":{"status":502,"message":"test failure"}}`), nil
					}
					return testSpotifyResponse(req, http.StatusCreated, `{"snapshot_id":"snapshot"}`), nil
				default:
					return nil, fmt.Errorf("unexpected Spotify request: %s", req.URL.Path)
				}
			})
			ids := make([]string, 101)
			tracks := make([]TrackInfo, 101)
			expected := make([]string, 101)
			for i := range ids {
				ids[i] = fmt.Sprintf("%022d", i)
				tracks[i].ID = ids[i]
				expected[i] = "spotify:track:" + ids[i]
			}
			cache := &resultsCache{entries: make(map[string]*cacheEntry)}
			cache.set("owner:"+strconv.Itoa(year), tracks, time.Minute)
			body, err := json.Marshal(createPlaylistRequest{Year: year, Name: "Mix", TrackIDs: ids})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewReader(body))
			req.AddCookie(&http.Cookie{Name: "session", Value: addTestSession(t, spotify.New(&http.Client{Transport: transport}))})
			w := httptest.NewRecorder()
			makePlaylistHandler(true, cache)(w, req)
			if len(batches) != 2 || len(batches[0]) != 100 || len(batches[1]) != 1 || !slices.Equal(append(batches[0], batches[1]...), expected) {
				t.Fatalf("track batching or order was lost: %v", batches)
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Error("playlist response may be cached")
			}
			if !failSecondBatch {
				if w.Code != http.StatusOK {
					t.Fatalf("successful write returned %d: %s", w.Code, w.Body.String())
				}
				return
			}
			var result apiErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadGateway || result.Code != "playlist_tracks_failed" || result.PlaylistURL != "https://open.spotify.com/playlist/created" {
				t.Fatalf("partial playlist was not reported: %d %+v", w.Code, result)
			}
		})
	}
}

func TestSongsResponseCannotBeStoredByBrowser(t *testing.T) {
	cache := &resultsCache{entries: make(map[string]*cacheEntry)}
	cache.set("owner:2025", []TrackInfo{{ID: "1234567890123456789012"}}, time.Minute)
	for _, signedIn := range []bool{false, true} {
		t.Run(fmt.Sprintf("signed_in_%t", signedIn), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/songs?year=2025", nil)
			if signedIn {
				req.AddCookie(&http.Cookie{Name: "session", Value: addTestSession(t, testOwnerClient("owner"))})
			}
			w := httptest.NewRecorder()
			makeSongsHandler(true, cache)(w, req)
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("private song response may be cached")
			}
			if signedIn && w.Code != http.StatusOK || !signedIn && w.Code != http.StatusUnauthorized {
				t.Fatalf("unexpected response: %d", w.Code)
			}
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func addTestSession(t *testing.T, client *spotify.Client) string {
	t.Helper()
	sessionID := generateRandom()
	mu.Lock()
	sessions[sessionID] = &sessionEntry{client: client, expiresAt: time.Now().Add(time.Hour)}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		delete(sessions, sessionID)
		mu.Unlock()
	})
	return sessionID
}

func TestResultsCache(t *testing.T) {
	c := &resultsCache{entries: make(map[string]*cacheEntry)}

	tracks := []TrackInfo{{ID: "a", Name: "Song A"}}

	// Not yet cached
	if _, ok := c.get("user:2024"); ok {
		t.Fatal("expected cache miss before set")
	}

	c.set("user:2024", tracks, time.Minute)

	got, ok := c.get("user:2024")
	if !ok {
		t.Fatal("expected cache hit after set")
	}
	if len(got) != 1 || got[0].ID != "a" {
		t.Errorf("unexpected cached value: %+v", got)
	}

	// Expired entry should be a miss
	c.set("user:2023", tracks, -time.Second)
	if _, ok := c.get("user:2023"); ok {
		t.Error("expected expired entry to be a cache miss")
	}

	// Empty slice should not be stored (simulates no discoveries found)
	c.set("user:2026", []TrackInfo{}, time.Minute)
	if _, ok := c.get("user:2026"); ok {
		t.Error("expected empty tracks to not be cached")
	}
}

func TestCleanExpiredSessions(t *testing.T) {
	mu.Lock()
	sessions["alive"] = &sessionEntry{client: spotify.New(http.DefaultClient), expiresAt: time.Now().Add(time.Hour)}
	sessions["dead"] = &sessionEntry{client: spotify.New(http.DefaultClient), expiresAt: time.Now().Add(-time.Second)}
	mu.Unlock()

	cleanExpiredSessions()

	mu.Lock()
	_, aliveOK := sessions["alive"]
	_, deadOK := sessions["dead"]
	delete(sessions, "alive")
	mu.Unlock()

	if !aliveOK {
		t.Error("expected live session to remain")
	}
	if deadOK {
		t.Error("expected expired session to be removed")
	}
}
