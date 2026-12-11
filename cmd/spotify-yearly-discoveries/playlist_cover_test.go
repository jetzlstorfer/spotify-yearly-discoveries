package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zmb3/spotify/v2"
)

func encodedTestImage(t *testing.T, width, height int, format string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestDecodeCoverImage(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    bool
		wantErr bool
	}{
		{name: "no cover requested"},
		{name: "square JPEG", input: encodedTestImage(t, 640, 640, "jpeg"), want: true},
		{name: "not base64", input: "not base64!", wantErr: true},
		{name: "PNG instead of JPEG", input: encodedTestImage(t, 640, 640, "png"), wantErr: true},
		{name: "not square", input: encodedTestImage(t, 640, 320, "jpeg"), wantErr: true},
		{name: "too small", input: encodedTestImage(t, 64, 64, "jpeg"), wantErr: true},
		{name: "too large", input: encodedTestImage(t, 2048, 2048, "jpeg"), wantErr: true},
		{name: "payload over Spotify limit", input: strings.Repeat("A", 256*1024+4), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := decodeCoverImage(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %t", err, tt.wantErr)
			}
			if (raw != nil) != tt.want {
				t.Errorf("returned %d bytes, want image = %t", len(raw), tt.want)
			}
		})
	}
}

func TestMakePlaylistHandler_UploadsTapeCover(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	year := time.Now().Year()
	trackID := "1234567890123456789012"
	cover := encodedTestImage(t, 640, 640, "jpeg")

	for _, tt := range []struct {
		name         string
		imageStatus  int
		wantUploaded bool
		wantWarning  string
	}{
		{name: "uploaded", imageStatus: http.StatusAccepted, wantUploaded: true},
		{name: "missing image upload permission", imageStatus: http.StatusForbidden, wantWarning: "log in again"},
		{name: "Spotify failure", imageStatus: http.StatusInternalServerError, wantWarning: "could not set the tape cover art"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var uploaded []byte
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case req.URL.Path == "/v1/me":
					return testSpotifyResponse(req, http.StatusOK, `{"id":"owner"}`), nil
				case req.URL.Path == "/v1/users/owner/playlists":
					return testSpotifyResponse(req, http.StatusCreated, `{"id":"created","name":"Mix","external_urls":{"spotify":"https://open.spotify.com/playlist/created"}}`), nil
				case req.URL.Path == "/v1/playlists/created/tracks":
					return testSpotifyResponse(req, http.StatusCreated, `{"snapshot_id":"snapshot"}`), nil
				case req.Method == http.MethodPut && req.URL.Path == "/v1/playlists/created/images":
					if got := req.Header.Get("Content-Type"); got != "image/jpeg" {
						t.Errorf("image content type = %q, want image/jpeg", got)
					}
					body, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					uploaded = body
					return testSpotifyResponse(req, tt.imageStatus, `{"error":{"status":`+strconv.Itoa(tt.imageStatus)+`,"message":"test"}}`), nil
				default:
					return nil, fmt.Errorf("unexpected Spotify request: %s %s", req.Method, req.URL.Path)
				}
			})
			cache := newResultsCache()
			cache.set("owner:"+strconv.Itoa(year), []TrackInfo{{ID: trackID}}, time.Minute)
			body, err := json.Marshal(createPlaylistRequest{Year: year, Name: "Mix", TrackIDs: []string{trackID}, CoverImage: cover})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewReader(body))
			req.AddCookie(&http.Cookie{Name: "session", Value: addTestSession(t, spotify.New(&http.Client{Transport: transport}))})
			w := httptest.NewRecorder()
			makePlaylistHandler(true, cache)(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want playlist creation to succeed regardless of cover upload; body: %s", w.Code, w.Body.String())
			}
			if string(uploaded) != cover {
				t.Error("Spotify did not receive the base64 cover image sent by the browser")
			}
			var resp createPlaylistResponse
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatal(err)
			}
			if resp.CoverUploaded != tt.wantUploaded {
				t.Errorf("coverUploaded = %t, want %t", resp.CoverUploaded, tt.wantUploaded)
			}
			if tt.wantWarning == "" && resp.CoverWarning != "" || !strings.Contains(strings.ToLower(resp.CoverWarning), strings.ToLower(tt.wantWarning)) {
				t.Errorf("coverWarning = %q, want it to contain %q", resp.CoverWarning, tt.wantWarning)
			}
		})
	}
}

func TestMakePlaylistHandler_RejectsInvalidCoverBeforeCreatingPlaylist(t *testing.T) {
	t.Setenv("START_YEAR", "2015")
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected Spotify request: %s %s", req.Method, req.URL.Path)
	})
	body, err := json.Marshal(createPlaylistRequest{
		Year: time.Now().Year(), Name: "Mix", TrackIDs: []string{"1234567890123456789012"}, CoverImage: "not an image",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: addTestSession(t, spotify.New(&http.Client{Transport: transport}))})
	w := httptest.NewRecorder()
	makePlaylistHandler(true, newResultsCache())(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", w.Code, http.StatusBadRequest, w.Body.String())
	}
	var resp apiErrorResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != "invalid_cover" {
		t.Errorf("code = %q, want invalid_cover", resp.Code)
	}
}
