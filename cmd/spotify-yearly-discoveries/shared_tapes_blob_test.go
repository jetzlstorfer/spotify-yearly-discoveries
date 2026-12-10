package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/zmb3/spotify/v2"
)

func testBlobStore(t *testing.T, transport roundTripperFunc) *blobTapeStore {
	t.Helper()
	client, err := azblob.NewClientWithNoCredential("https://tapes.example.test/", &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{
			Transport: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				// Canonicalize SDK headers as a real HTTP server would.
				request := req.Clone(req.Context())
				request.Header = make(http.Header)
				for key, values := range req.Header {
					for _, value := range values {
						request.Header.Add(key, value)
					}
				}
				return transport(request)
			})},
			Retry: policy.RetryOptions{MaxRetries: -1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &blobTapeStore{client: client, container: "tapes"}
}

func testBlobResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: http.Header{
			"Content-Type": {"application/xml"},
			"Etag":         {`"version-1"`},
		},
		Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

func testBlobError(req *http.Request, status int, code string) *http.Response {
	response := testBlobResponse(req, status, fmt.Sprintf("<Error><Code>%s</Code><Message>Storage failed</Message></Error>", code))
	response.Header.Set("x-ms-error-code", code)
	return response
}

func TestBlobTapeStorePersistsAndRevokesOnlyOwnedSelection(t *testing.T) {
	var stored []byte
	var blobPath string
	deleted := false
	deleteCalls := 0
	store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
		if blobPath != "" && req.URL.Path != blobPath {
			t.Fatalf("unexpected blob path: %s", req.URL.Path)
		}
		switch req.Method {
		case http.MethodPut:
			if req.Header.Get("If-None-Match") != "*" || req.Header.Get("x-ms-blob-content-type") != "application/json" {
				t.Fatal("creation must preserve existing blobs and use JSON content")
			}
			var err error
			stored, err = io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			blobPath = req.URL.Path
			return testBlobResponse(req, http.StatusCreated, ""), nil
		case http.MethodGet:
			if deleted {
				return testBlobError(req, http.StatusNotFound, "BlobNotFound"), nil
			}
			return testBlobResponse(req, http.StatusOK, string(stored)), nil
		case http.MethodDelete:
			deleteCalls++
			if req.Header.Get("If-Match") != `"version-1"` {
				t.Fatal("revocation must be conditional on the record whose owner was checked")
			}
			deleted = true
			return testBlobResponse(req, http.StatusAccepted, ""), nil
		default:
			return nil, fmt.Errorf("unexpected blob request: %s %s", req.Method, req.URL.Path)
		}
	})
	ids := []spotify.ID{"1234567890123456789012", "2234567890123456789012"}
	tape, err := store.create(t.Context(), tapeOwner("owner"), 2025, ids)
	if err != nil {
		t.Fatal(err)
	}
	if blobPath != "/tapes/"+tape.ID+".json" {
		t.Fatalf("incorrect blob name: %s", blobPath)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stored, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 6 {
		t.Fatalf("unexpected persistent fields: %v", fields)
	}
	for key := range fields {
		if !slices.Contains([]string{"version", "id", "owner", "year", "trackIds", "createdAt"}, key) {
			t.Fatalf("private metadata must not be persisted: %s", key)
		}
	}
	reopened := &blobTapeStore{client: store.client, container: store.container}
	read, err := reopened.get(t.Context(), tape.ID)
	if err != nil || read.Owner != tape.Owner || !slices.Equal(read.TrackIDs, ids) {
		t.Fatalf("reopened tape = %+v, error = %v", read, err)
	}
	if err := reopened.revoke(t.Context(), tape.ID, tapeOwner("other")); !errors.Is(err, os.ErrNotExist) || deleteCalls != 0 {
		t.Fatalf("another owner attempted a deletion: calls=%d error=%v", deleteCalls, err)
	}
	if err := reopened.revoke(t.Context(), tape.ID, tape.Owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.get(t.Context(), tape.ID); !errors.Is(err, os.ErrNotExist) || deleteCalls != 1 {
		t.Fatalf("revoked tape remains available: calls=%d error=%v", deleteCalls, err)
	}
}

func TestBlobTapeStoreListPagesAndConcurrentRevocation(t *testing.T) {
	owner := tapeOwner("owner")
	older := newSharedTape(owner, 2024, []spotify.ID{"1234567890123456789012"})
	newer := newSharedTape(owner, 2025, older.TrackIDs)
	newer.CreatedAt = older.CreatedAt.Add(time.Hour)
	other := newSharedTape(tapeOwner("other"), 2025, older.TrackIDs)
	revokedID := strings.Repeat("a", 32)
	records := map[string]string{}
	for _, tape := range []sharedTape{older, newer, other} {
		data, err := json.Marshal(tape)
		if err != nil {
			t.Fatal(err)
		}
		records["/tapes/"+tape.ID+".json"] = string(data)
	}
	listCalls := 0
	store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			return nil, fmt.Errorf("unexpected method %s", req.Method)
		}
		if req.URL.Query().Get("comp") == "list" {
			listCalls++
			var ids []string
			var marker string
			switch req.URL.Query().Get("marker") {
			case "":
				ids, marker = []string{older.ID, other.ID}, "next-page"
			case "next-page":
				ids = []string{revokedID, newer.ID}
			default:
				t.Fatalf("unexpected pagination marker: %s", req.URL.Query().Get("marker"))
			}
			var items strings.Builder
			for _, id := range ids {
				fmt.Fprintf(&items, "<Blob><Name>%s.json</Name></Blob>", id)
			}
			body := fmt.Sprintf("<EnumerationResults><Blobs>%s</Blobs><NextMarker>%s</NextMarker></EnumerationResults>", items.String(), marker)
			return testBlobResponse(req, http.StatusOK, body), nil
		}
		if body, ok := records[req.URL.Path]; ok {
			return testBlobResponse(req, http.StatusOK, body), nil
		}
		return testBlobError(req, http.StatusNotFound, "BlobNotFound"), nil
	})
	tapes, err := store.list(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if listCalls != 2 || len(tapes) != 2 || tapes[0].ID != newer.ID || tapes[1].ID != older.ID {
		t.Fatalf("pagination, ownership, or ordering failed: pages=%d tapes=%+v", listCalls, tapes)
	}
}

func TestBlobTapeReadFailuresRemainExplicit(t *testing.T) {
	tape := newSharedTape(tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
	valid, err := json.Marshal(tape)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name       string
		status     int
		code       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"revoked blob", 404, "BlobNotFound", "", 404, "share_not_found"},
		{"missing container", 404, "ContainerNotFound", "", 500, "share_storage_failed"},
		{"permission denied", 403, "AuthorizationPermissionMismatch", "", 500, "share_storage_failed"},
		{"malformed record", 200, "", "{", 500, "share_storage_failed"},
		{"invalid schema", 200, "", "{}", 500, "share_storage_failed"},
		{"oversized record", 200, "", string(valid) + strings.Repeat(" ", 256*1024), 500, "share_storage_failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
				if tt.code != "" {
					return testBlobError(req, tt.status, tt.code), nil
				}
				return testBlobResponse(req, tt.status, tt.body), nil
			})
			sharing := &tapeSharing{store: store}
			w := httptest.NewRecorder()
			newWebMux(true, nil, sharing).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/shared-tapes/"+tape.ID, nil))
			var body apiErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.wantStatus || body.Code != tt.wantCode {
				t.Fatalf("storage failure misreported: status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestBlobTapeStoreRejectsFailedWritesAndUnsafeRevocation(t *testing.T) {
	t.Run("failed upload", func(t *testing.T) {
		store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
			return testBlobError(req, http.StatusForbidden, "AuthorizationPermissionMismatch"), nil
		})
		tape, err := store.create(t.Context(), tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
		if err == nil || tape.ID != "" {
			t.Fatalf("failed upload looked like a published tape: %+v, %v", tape, err)
		}
	})
	for _, missingETag := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing ETag=%t", missingETag), func(t *testing.T) {
			tape := newSharedTape(tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
			data, err := json.Marshal(tape)
			if err != nil {
				t.Fatal(err)
			}
			deletes := 0
			store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodDelete {
					deletes++
					return testBlobError(req, http.StatusPreconditionFailed, "ConditionNotMet"), nil
				}
				response := testBlobResponse(req, http.StatusOK, string(data))
				if missingETag {
					response.Header.Del("ETag")
				}
				return response, nil
			})
			err = store.revoke(t.Context(), tape.ID, tape.Owner)
			if err == nil || (missingETag && deletes != 0) || (!missingETag && !bloberror.HasCode(err, bloberror.ConditionNotMet)) {
				t.Fatalf("unsafe or failed deletion was accepted: deletes=%d error=%v", deletes, err)
			}
		})
	}
}

func TestBlobTapeStoreHonorsCancellationAndRejectsInvalidIDs(t *testing.T) {
	store := testBlobStore(t, func(req *http.Request) (*http.Response, error) {
		if !errors.Is(req.Context().Err(), context.Canceled) {
			t.Errorf("request lost cancellation or used an invalid ID: %s", req.URL.Path)
			return nil, errors.New("unexpected storage request")
		}
		return nil, req.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.get(ctx, strings.Repeat("a", 32)); !errors.Is(err, context.Canceled) {
		t.Fatalf("request cancellation was lost: %v", err)
	}
	for _, id := range []string{"../outside", strings.Repeat("A", 32)} {
		if _, err := store.get(t.Context(), id); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid ID accepted: %s, %v", id, err)
		}
	}
}

func TestSharedTapeStoreConfiguration(t *testing.T) {
	t.Run("local files need no Azure credentials", func(t *testing.T) {
		t.Setenv("SHARE_BLOB_ENDPOINT", "")
		t.Setenv("AZURE_CLIENT_ID", "")
		t.Setenv("SHARE_DATA_DIR", t.TempDir())
		store, err := newSharedTapeStore()
		if err != nil {
			t.Fatal(err)
		}
		tape, err := store.create(t.Context(), tapeOwner("owner"), 2025, []spotify.ID{"1234567890123456789012"})
		if err != nil {
			t.Fatal(err)
		}
		reopened, err := newSharedTapeStore()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reopened.get(t.Context(), tape.ID); err != nil {
			t.Fatal(err)
		}
	})
	for _, tt := range []struct {
		name      string
		endpoint  string
		container string
		clientID  string
	}{
		{"HTTP endpoint", "http://tapes.example.test", "tapes", "identity"},
		{"credential query", "https://tapes.example.test/?sig=not-a-real-secret", "tapes", "identity"},
		{"container path", "https://tapes.example.test/tapes", "tapes", "identity"},
		{"invalid container", "https://tapes.example.test", "../other", "identity"},
		{"missing identity", "https://tapes.example.test", "tapes", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "must-not-be-created")
			t.Setenv("SHARE_DATA_DIR", directory)
			t.Setenv("SHARE_BLOB_ENDPOINT", tt.endpoint)
			t.Setenv("SHARE_BLOB_CONTAINER", tt.container)
			t.Setenv("AZURE_CLIENT_ID", tt.clientID)
			if _, err := newSharedTapeStore(); err == nil {
				t.Fatal("invalid Blob Storage configuration was accepted")
			}
			if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid cloud configuration fell back to local files: %v", err)
			}
		})
	}
}
