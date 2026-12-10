package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zmb3/spotify/v2"
)

func testSpotifyResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func testOwnerClient(userID string) *spotify.Client {
	return spotify.New(&http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/v1/me" {
			return nil, fmt.Errorf("unexpected Spotify request: %s %s", req.Method, req.URL.Path)
		}
		return testSpotifyResponse(req, http.StatusOK, fmt.Sprintf(`{"id":%q}`, userID)), nil
	})})
}

func testTapeSharing(t *testing.T, catalog *spotify.Client) *tapeSharing {
	t.Helper()
	store, err := newTapeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &tapeSharing{store: store, catalog: catalog, discoveries: &resultsCache{entries: make(map[string]*cacheEntry)}, onlyLoved: true}
}

func TestTapeStorePersistsSelectionAndEnforcesOwnership(t *testing.T) {
	directory := t.TempDir()
	store, err := newTapeStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	owner := tapeOwner("owner")
	ids := []spotify.ID{"1234567890123456789012", "2234567890123456789012"}
	tape, err := store.create(t.Context(), owner, 2025, ids)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := newTapeStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := reopened.get(t.Context(), tape.ID)
	if err != nil || !slices.Equal(stored.TrackIDs, ids) {
		t.Fatalf("reopened tape = %+v, error = %v", stored, err)
	}
	data, err := os.ReadFile(filepath.Join(directory, tape.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		if !slices.Contains([]string{"version", "id", "owner", "year", "trackIds", "createdAt"}, key) {
			t.Errorf("unexpected persistent field %q; song metadata and tokens must not be stored", key)
		}
	}
	for _, ownerCase := range []struct {
		owner string
		count int
	}{{owner, 1}, {tapeOwner("other"), 0}} {
		tapes, err := reopened.list(t.Context(), ownerCase.owner)
		if err != nil || len(tapes) != ownerCase.count {
			t.Fatalf("list returned %d tapes, want %d; error = %v", len(tapes), ownerCase.count, err)
		}
	}
	if err := reopened.revoke(t.Context(), tape.ID, tapeOwner("other")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other owner revoke error = %v", err)
	}
	if _, err := reopened.get(t.Context(), tape.ID); err != nil {
		t.Fatalf("other owner removed the tape: %v", err)
	}
	if err := reopened.revoke(t.Context(), tape.ID, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.get(t.Context(), tape.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("revoked tape remains available: %v", err)
	}
	for _, id := range []string{"../outside", strings.Repeat("a", 31), strings.Repeat("A", 32)} {
		if _, err := store.get(t.Context(), id); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("invalid ID %q was accepted: %v", id, err)
		}
	}
}

func TestShareCreationRequiresConsentAndSelectedDiscoveries(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	year := time.Now().Year()
	session := addTestSession(t, testOwnerClient("owner"))
	cases := []struct {
		name    string
		signed  bool
		consent bool
		ids     []string
		status  int
	}{
		{"signed out", false, true, []string{"1234567890123456789012"}, http.StatusUnauthorized},
		{"no consent", true, false, []string{"1234567890123456789012"}, http.StatusBadRequest},
		{"outside discoveries", true, true, []string{"3234567890123456789012"}, http.StatusBadRequest},
		{"duplicate", true, true, []string{"1234567890123456789012", "1234567890123456789012"}, http.StatusBadRequest},
		{"selected subset", true, true, []string{"2234567890123456789012"}, http.StatusCreated},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			sharing := testTapeSharing(t, nil)
			sharing.discoveries.set("owner:"+strconv.Itoa(year), []TrackInfo{{ID: "1234567890123456789012"}, {ID: "2234567890123456789012"}}, time.Minute)
			ids, err := json.Marshal(tt.ids)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/shares", strings.NewReader(fmt.Sprintf(`{"year":%d,"trackIds":%s,"consent":%t}`, year, ids, tt.consent)))
			if tt.signed {
				req.AddCookie(&http.Cookie{Name: "session", Value: session})
			}
			w := httptest.NewRecorder()
			newWebMux(true, sharing.discoveries, sharing).ServeHTTP(w, req)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tt.status, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Error("share response may be cached")
			}
			tapes, err := sharing.store.list(t.Context(), tapeOwner("owner"))
			if err != nil {
				t.Fatal(err)
			}
			if tt.status != http.StatusCreated {
				if len(tapes) != 0 {
					t.Fatal("invalid request published a tape")
				}
				return
			}
			var summary shareSummary
			if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil {
				t.Fatal(err)
			}
			if len(tapes) != 1 || !slices.Equal(tapes[0].TrackIDs, []spotify.ID{"2234567890123456789012"}) || summary.Path != "/t/"+tapes[0].ID {
				t.Fatalf("published selection or path incorrect: %+v, %+v", tapes, summary)
			}
			if strings.Contains(w.Body.String(), "owner") || strings.Contains(w.Body.String(), "trackIds") {
				t.Fatal("share summary exposed private storage fields")
			}
		})
	}
}

func TestSharedTapePublicReadRefreshAndRevocation(t *testing.T) {
	catalogCalls := 0
	catalog := spotify.New(&http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/v1/tracks" || req.URL.Query().Get("ids") != "1234567890123456789012,2234567890123456789012" {
			return nil, fmt.Errorf("unexpected catalog request: %s %s", req.Method, req.URL)
		}
		catalogCalls++
		return testSpotifyResponse(req, http.StatusOK, fmt.Sprintf(`{"tracks":[{"id":"1234567890123456789012","name":"Revision %d","artists":[],"album":{"name":"Album","release_date":"2025-01-01"}},null]}`, catalogCalls)), nil
	})})
	sharing := testTapeSharing(t, catalog)
	tape, err := sharing.store.create(t.Context(), tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012", "2234567890123456789012"})
	if err != nil {
		t.Fatal(err)
	}
	mux := newWebMux(true, sharing.discoveries, sharing)
	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/t/"+tape.ID, nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Yearly Discoveries Mixtape") {
		t.Fatalf("anonymous shared page failed: %d", page.Code)
	}
	if page.Header().Get("Referrer-Policy") != "no-referrer" || page.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
		t.Error("shared page lacks privacy headers")
	}
	for visit := 1; visit <= 2; visit++ {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("anonymous tape failed: %d: %s", w.Code, w.Body.String())
		}
		var result struct {
			Tracks      []TrackInfo `json:"tracks"`
			Unavailable int         `json:"unavailable"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Tracks) != 2 || result.Tracks[0].Name != fmt.Sprintf("Revision %d", visit) || result.Tracks[1].ID != "2234567890123456789012" || result.Unavailable != 1 {
			t.Fatalf("metadata was stale or unavailable song lost its position: %+v", result)
		}
		if strings.Contains(w.Body.String(), tape.Owner) || result.Tracks[0].Playlist != "" {
			t.Fatal("public data exposed owner or source playlist information")
		}
	}
	for _, tt := range []struct {
		user   string
		status int
	}{{"", http.StatusUnauthorized}, {"other", http.StatusNotFound}, {"owner", http.StatusNoContent}} {
		req := httptest.NewRequest(http.MethodDelete, "/api/shares/"+tape.ID, nil)
		if tt.user != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: addTestSession(t, testOwnerClient(tt.user))})
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tt.status {
			t.Fatalf("revoke as %q: status = %d, want %d", tt.user, w.Code, tt.status)
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
	if w.Code != http.StatusNotFound || catalogCalls != 2 {
		t.Fatalf("revoked tape fetched metadata or remained public: status=%d calls=%d", w.Code, catalogCalls)
	}
}

func TestSharedTapeCatalogBatching(t *testing.T) {
	var sizes []int
	catalog := spotify.New(&http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		ids := strings.Split(req.URL.Query().Get("ids"), ",")
		sizes = append(sizes, len(ids))
		tracks := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			tracks = append(tracks, map[string]string{"id": id, "name": id})
		}
		data, err := json.Marshal(map[string]any{"tracks": tracks})
		if err != nil {
			return nil, err
		}
		return testSpotifyResponse(req, http.StatusOK, string(data)), nil
	})})
	sharing := testTapeSharing(t, catalog)
	ids := make([]spotify.ID, 101)
	for i := range ids {
		ids[i] = spotify.ID(fmt.Sprintf("%022d", i))
	}
	tape, err := sharing.store.create(t.Context(), tapeOwner("owner"), 2025, ids)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	newWebMux(true, sharing.discoveries, sharing).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
	if w.Code != http.StatusOK || !slices.Equal(sizes, []int{50, 50, 1}) {
		t.Fatalf("batching failed: status=%d batches=%v body=%s", w.Code, sizes, w.Body.String())
	}
	var result struct {
		Tracks []TrackInfo `json:"tracks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tracks) != len(ids) {
		t.Fatalf("track count = %d, want %d", len(result.Tracks), len(ids))
	}
	for i, track := range result.Tracks {
		if track.ID != string(ids[i]) {
			t.Errorf("track %d out of order: %s", i, track.ID)
		}
	}
}

func TestSharedTapeRevocationDuringMetadataFetch(t *testing.T) {
	sharing := testTapeSharing(t, nil)
	tape, err := sharing.store.create(t.Context(), tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
	if err != nil {
		t.Fatal(err)
	}
	sharing.catalog = spotify.New(&http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if err := sharing.store.revoke(req.Context(), tape.ID, tape.Owner); err != nil {
			return nil, err
		}
		return testSpotifyResponse(req, http.StatusOK, `{"tracks":[{"id":"1234567890123456789012","name":"Must not be published"}]}`), nil
	})})
	w := httptest.NewRecorder()
	newWebMux(true, sharing.discoveries, sharing).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "Must not be published") {
		t.Fatalf("revoked in-flight data was published: %d %s", w.Code, w.Body.String())
	}
}

func TestSharedTapeDoesNotHideCatalogFailures(t *testing.T) {
	for _, body := range []string{`{"tracks":[]}`, `{"tracks":"invalid"}`} {
		t.Run(body, func(t *testing.T) {
			catalog := spotify.New(&http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				return testSpotifyResponse(req, http.StatusOK, body), nil
			})})
			sharing := testTapeSharing(t, catalog)
			tape, err := sharing.store.create(t.Context(), tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			newWebMux(true, sharing.discoveries, sharing).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
			if w.Code != http.StatusBadGateway {
				t.Fatalf("invalid catalog response became success: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
