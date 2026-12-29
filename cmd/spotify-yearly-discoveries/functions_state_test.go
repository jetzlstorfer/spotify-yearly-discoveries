package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func fixtureFunctionStore(t *testing.T, queued *string) *functionStateStore {
	t.Helper()
	records := make(map[string][]byte)
	transport := transportFunc(func(req *http.Request) (*http.Response, error) {
		respond := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		}
		if strings.Contains(req.URL.Path, "/messages") {
			var message struct {
				Text string `xml:"MessageText"`
			}
			if err := xml.NewDecoder(req.Body).Decode(&message); err != nil {
				return nil, err
			}
			*queued = message.Text
			return respond(http.StatusCreated, `<?xml version="1.0" encoding="utf-8"?><QueueMessagesList><QueueMessage><MessageId>id</MessageId><InsertionTime>Mon, 02 Jan 2006 15:04:05 GMT</InsertionTime><ExpirationTime>Mon, 02 Jan 2006 15:04:05 GMT</ExpirationTime><PopReceipt>receipt</PopReceipt><TimeNextVisible>Mon, 02 Jan 2006 15:04:05 GMT</TimeNextVisible></QueueMessage></QueueMessagesList>`)
		}
		path := req.URL.Path
		switch req.Method {
		case http.MethodPut:
			data, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			records[path] = data
			return respond(http.StatusCreated, "")
		case http.MethodGet:
			if data, ok := records[path]; ok {
				return respond(http.StatusOK, string(data))
			}
			response, err := respond(http.StatusNotFound, "")
			response.Header.Set("x-ms-error-code", "BlobNotFound")
			return response, err
		case http.MethodDelete:
			delete(records, path)
			return respond(http.StatusAccepted, "")
		default:
			return nil, errors.New("unexpected fixture storage operation")
		}
	})
	options := azcore.ClientOptions{Transport: transport}
	blobs, err := azblob.NewClientWithNoCredential("https://state.blob.core.windows.net/", &azblob.ClientOptions{ClientOptions: options})
	if err != nil {
		t.Fatal(err)
	}
	queues, err := azqueue.NewServiceClientWithNoCredential("https://state.queue.core.windows.net/", &azqueue.ClientOptions{ClientOptions: options})
	if err != nil {
		t.Fatal(err)
	}
	return &functionStateStore{
		blobs: blobs, queue: queues.NewQueueClient("discovery-jobs"), container: "function-state",
		encryptionKey: bytes.Repeat([]byte{0x42}, 32),
	}
}

func TestEnqueueDiscoveryBase64EncodesQueueMessage(t *testing.T) {
	var queued string
	store := fixtureFunctionStore(t, &queued)
	job, err := store.enqueueDiscovery(context.Background(), "user", "session", 2025)
	if err != nil {
		t.Fatalf("enqueue discovery job: %v", err)
	}

	decoded, err := base64.StdEncoding.DecodeString(queued)
	if err != nil {
		t.Fatalf("queue message %q is not base64, so Functions would poison it: %v", queued, err)
	}
	var message discoveryJobMessage
	if err := json.Unmarshal(decoded, &message); err != nil || message.JobID != job.ID {
		t.Fatalf("decoded queue message = %q (%v), want job ID %q", decoded, err, job.ID)
	}
}

func TestLoadDiscoveriesOnlyServesMatchingNonEmptyTapes(t *testing.T) {
	store := &functionStateStore{encryptionKey: bytes.Repeat([]byte{0x42}, 32), container: "function-state"}
	song := []TrackInfo{{ID: "track-1", Name: "Song"}}
	cases := []struct {
		name      string
		tracks    []TrackInfo
		filter    *string
		onlyLoved bool
		wantHit   bool
	}{
		{"matching all-songs tape", song, ptr("all-songs"), false, true},
		{"matching saved-only tape", song, ptr("saved-only"), true, true},
		{"empty tape is rescanned", []TrackInfo{}, ptr("all-songs"), false, false},
		{"saved-only tape is not served for all songs", song, ptr("saved-only"), false, false},
		{"tape without a recorded filter is rescanned", song, nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value := map[string]any{"userId": "user", "year": 2025, "tracks": tc.tracks, "expiresAt": time.Now().Add(time.Hour)}
			if tc.filter != nil {
				value["filter"] = *tc.filter
			}
			plain, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			sealed, err := store.seal(plain)
			if err != nil {
				t.Fatal(err)
			}
			blobs, err := azblob.NewClientWithNoCredential("https://state.blob.core.windows.net/", &azblob.ClientOptions{ClientOptions: azcore.ClientOptions{
				Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(sealed)), Request: req}, nil
				}),
			}})
			if err != nil {
				t.Fatal(err)
			}
			store.blobs = blobs

			got, err := store.loadDiscoveries(context.Background(), "user", 2025, tc.onlyLoved)
			if tc.wantHit {
				if err != nil || len(got) != 1 {
					t.Fatalf("loadDiscoveries = %v, %v; want the cached track", got, err)
				}
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("loadDiscoveries = %v, %v; want os.ErrNotExist so the year is rescanned", got, err)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestFunctionStateEncryptionRoundTrip(t *testing.T) {
	store := &functionStateStore{encryptionKey: bytes.Repeat([]byte{0x42}, 32)}
	plaintext := []byte(`{"session":"private"}`)

	sealed, err := store.seal(plaintext)
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}
	if bytes.Contains(sealed, plaintext) {
		t.Fatal("sealed state contains the plaintext")
	}

	got, err := store.unseal(sealed)
	if err != nil {
		t.Fatalf("unseal state: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("unsealed state = %q, want %q", got, plaintext)
	}
}

func TestFunctionStateEncryptionRejectsTamperedAndTruncatedData(t *testing.T) {
	store := &functionStateStore{encryptionKey: bytes.Repeat([]byte{0x24}, 32)}
	sealed, err := store.seal([]byte("sensitive"))
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := store.unseal(tampered); err == nil {
		t.Fatal("unseal accepted tampered state")
	}
	if _, err := store.unseal([]byte{1, 2, 3}); err == nil {
		t.Fatal("unseal accepted truncated state")
	}
}
