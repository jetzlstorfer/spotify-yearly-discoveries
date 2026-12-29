//go:build azurefunctions

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/azure/azure-functions-golang-worker/sdk/bindings"
	"github.com/zmb3/spotify/v2"
	"golang.org/x/oauth2"
)

func TestFunctionRoutesPreservePaths(t *testing.T) {
	t.Setenv("REDIRECT_URI", "https://mixtape.example/api/callback")
	original := functionState
	t.Cleanup(func() { functionState = original })
	// Public requests must not access Blob storage, even with a session cookie.
	functionState = &functionStateStore{}
	sharing := testTapeSharing(t, nil)
	site := newWebMux(true, sharing.discoveries, sharing)
	tests := []struct {
		path   string
		status int
		body   []byte
	}{
		{"/", 200, indexHTML},
		{"/index.html", 200, indexHTML},
		{"/faq", 200, faqHTML},
		{"/faq.html", 200, faqHTML},
		{"/t/" + strings.Repeat("a", 32), 200, indexHTML},
		{"/t/invalid", 404, nil},
		{"/sw.js", 200, serviceWorkerJS},
		{"/manifest.webmanifest", 200, webManifest},
		{"/icon.svg", 200, appIcon},
		{"/tailwind.min.css", 200, tailwindCSS},
		{"/missing.css", 404, nil},
		{"/api", 404, nil},
		{"/api/unknown", 404, nil},
		{"/songs", 404, nil},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				r := httptest.NewRequest(method, test.path, nil)
				r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "unused"})
				w := httptest.NewRecorder()
				site.ServeHTTP(w, r)
				if w.Code != test.status || strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
					t.Fatalf("%s returned %d, cache %q", method, w.Code, w.Header().Get("Cache-Control"))
				}
				if test.status == 200 && ((method == "GET" && !bytes.Equal(w.Body.Bytes(), test.body)) || (method == "HEAD" && w.Body.Len() != 0)) {
					t.Errorf("unexpected %s body", method)
				}
			}
		})
	}
}

func TestFunctionRedirect(t *testing.T) {
	for _, bad := range []string{"", "http://example.org/api/callback", "https://user@example.org/api/callback", "https://example.org/callback", "https://example.org/api/callback?x=1"} {
		if validFunctionRedirect(bad) {
			t.Errorf("accepted redirect %q", bad)
		}
	}
	const redirect = "https://mixtape.example/api/callback"
	if !validFunctionRedirect(redirect) {
		t.Fatal("canonical redirect rejected")
	}
	t.Setenv("REDIRECT_URI", redirect)
	r := httptest.NewRequest("GET", "http://internal.example/api/login", nil)
	r.Header.Set("X-Forwarded-Proto", "http")
	w := httptest.NewRecorder()
	newWebMux(false, newResultsCache(), nil).ServeHTTP(w, r)
	location, err := w.Result().Location()
	cookies := w.Result().Cookies()
	if err != nil || location.Query().Get("redirect_uri") != redirect || len(cookies) != 1 || !cookies[0].Secure {
		t.Fatal("login must use the configured HTTPS origin regardless of proxy headers")
	}
}

func TestFunctionSessionAcrossColdStarts(t *testing.T) {
	t.Setenv("SPOTIFY_ID", "fixture")
	t.Setenv("SPOTIFY_SECRET", "fixture")
	t.Setenv("REDIRECT_URI", "https://mixtape.example/api/callback")
	t.Setenv("ONLY_LOVED_SONGS", "false")
	t.Setenv("START_YEAR", "2015")
	original := functionState
	t.Cleanup(func() { functionState = original })
	var queued string
	functionState = fixtureFunctionStore(t, &queued)
	const track = `{"type":"track","id":"1234567890123456789012","album":{"release_date":"2025-02-01"}}`
	var playlists int
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/token":
			return testSpotifyResponse(r, 200, `{"access_token":"fixture","token_type":"Bearer"}`), nil
		case "GET /v1/me":
			return testSpotifyResponse(r, 200, `{"id":"owner"}`), nil
		case "GET /v1/me/playlists":
			return testSpotifyResponse(r, 200, `{"items":[{"id":"source","name":"2025","owner":{"id":"owner"}}]}`), nil
		case "GET /v1/playlists/source/tracks":
			return testSpotifyResponse(r, 200, `{"items":[{"track":`+track+`}]}`), nil
		case "GET /v1/me/tracks/contains":
			return testSpotifyResponse(r, 200, `[true]`), nil
		case "GET /v1/tracks":
			return testSpotifyResponse(r, 200, `{"tracks":[`+track+`]}`), nil
		case "POST /v1/users/owner/playlists":
			playlists++
			var input struct{ Public bool }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Public {
				t.Error("expected a private playlist")
			}
			return testSpotifyResponse(r, 201, `{"id":"new"}`), nil
		case "POST /v1/playlists/new/tracks":
			return testSpotifyResponse(r, 201, `{}`), nil
		default:
			return nil, fmt.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.Path)
		}
	})}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, client)
	sharing := testTapeSharing(t, spotify.New(client))
	sharing.onlyLoved = false
	request := func(method, path, body string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		// Recreate the mux and memory cache for each request. Only durable records survive.
		sharing.discoveries = &resultsCache{entries: make(map[string]*cacheEntry)}
		site := newWebMux(false, sharing.discoveries, sharing)
		r := httptest.NewRequestWithContext(ctx, method, "https://mixtape.example"+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		site.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s %s: status %d, cache %q", method, r.URL.Path, w.Code, w.Header().Get("Cache-Control"))
		}
		return w
	}
	state := request("GET", "/api/login", "", nil, 302).Result().Cookies()[0]
	request("GET", "/api/callback?state=wrong&code=fixture", "", state, 403)
	callback := request("GET", "/api/callback?state="+state.Value+"&code=fixture", "", state, 302)
	cookies := callback.Result().Cookies()
	if len(cookies) != 2 || cookies[0].MaxAge >= 0 || cookies[1].Name != sessionCookieName || !cookies[1].HttpOnly || !cookies[1].Secure {
		t.Fatal("callback must expire OAuth state and set a secure session")
	}
	session := cookies[1]
	request("GET", "/api/me", "", session, 200)
	var job discoveryJobResponse
	if err := json.Unmarshal(request("GET", "/api/songs?year=2025", "", session, 202).Body.Bytes(), &job); err != nil || job.Status != "queued" {
		t.Fatal("scan was not queued")
	}
	message, err := base64.StdEncoding.DecodeString(queued)
	if err != nil {
		t.Fatal(err)
	}
	if err := processDiscoveryMessage(ctx, bindings.QueueMessage{Body: message}); err != nil {
		t.Fatal(err)
	}
	poll := "/api/jobs/" + job.JobID
	if err := json.Unmarshal(request("GET", poll, "", session, 200).Body.Bytes(), &job); err != nil || job.Status != "succeeded" || len(job.Tracks) != 1 {
		t.Fatal("missing completed scan")
	}
	other := &http.Cookie{Name: sessionCookieName, Value: generateRandom()}
	record := functionSession{UserID: "other", Token: &oauth2.Token{AccessToken: "other"}, ExpiresAt: time.Now().Add(time.Hour)}
	if err := functionState.saveSession(ctx, other.Value, record); err != nil {
		t.Fatal(err)
	}
	request("GET", poll, "", other, 404)
	record.ExpiresAt = time.Now().Add(-time.Hour)
	if err := functionState.saveSession(ctx, other.Value, record); err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/me", "", other, 401)
	const selection = `{"year":2025,"trackIds":["1234567890123456789012"],`
	var share shareSummary
	if err := json.Unmarshal(request("POST", "/api/shares", selection+`"consent":true}`, session, 201).Body.Bytes(), &share); err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/shared-tapes/"+share.ID, "", nil, 200)
	request("DELETE", "/api/shares/"+share.ID, "", session, 204)
	request("GET", "/api/shared-tapes/"+share.ID, "", nil, 404)
	if playlists != 0 {
		t.Fatal("sharing created a playlist")
	}
	request("POST", "/api/playlists", selection+`"name":"Mix"}`, session, 200)
	if playlists != 1 {
		t.Fatal("expected exactly one explicit playlist creation")
	}
	request("GET", "/api/logout", "", session, 303)
	request("GET", "/api/me", "", session, 401)
}
