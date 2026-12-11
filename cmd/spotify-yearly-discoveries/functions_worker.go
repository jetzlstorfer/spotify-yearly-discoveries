//go:build azurefunctions

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
)

func newFunctionStateStore() (*functionStateStore, error) {
	endpoint := os.Getenv("SHARE_BLOB_ENDPOINT")
	if endpoint == "" {
		return nil, errors.New("SHARE_BLOB_ENDPOINT is required for Azure Functions state")
	}
	accountURL, err := url.Parse(endpoint)
	if err != nil || accountURL.Scheme != "https" || accountURL.Host == "" || accountURL.User != nil ||
		accountURL.RawQuery != "" || accountURL.Fragment != "" || (accountURL.Path != "" && accountURL.Path != "/") {
		return nil, errors.New("SHARE_BLOB_ENDPOINT must be an HTTPS account endpoint")
	}
	container := getEnvOr("FUNCTION_STATE_CONTAINER", "function-state")
	queueName := getEnvOr("DISCOVERY_QUEUE_NAME", "discovery-jobs")
	clientID := os.Getenv("AZURE_CLIENT_ID")
	if clientID == "" {
		return nil, errors.New("AZURE_CLIENT_ID is required for Functions state managed identity authentication")
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("SESSION_ENCRYPTION_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("SESSION_ENCRYPTION_KEY must be base64-encoded 32-byte key material")
	}
	options := azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: 2, TryTimeout: 15 * time.Second}}
	credential, err := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{
		ID: azidentity.ClientID(clientID), ClientOptions: options,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize Functions state managed identity: %w", err)
	}
	blobs, err := azblob.NewClient(endpoint, credential, &azblob.ClientOptions{ClientOptions: options})
	if err != nil {
		return nil, fmt.Errorf("initialize Functions state Blob client: %w", err)
	}
	queueEndpoint := os.Getenv("DISCOVERY_QUEUE_ENDPOINT")
	if queueEndpoint == "" {
		queueEndpoint = "https://" + strings.Split(accountURL.Host, ".")[0] + ".queue.core.windows.net/"
	}
	queues, err := azqueue.NewServiceClient(queueEndpoint, credential, &azqueue.ClientOptions{ClientOptions: options})
	if err != nil {
		return nil, fmt.Errorf("initialize discovery queue client: %w", err)
	}
	return &functionStateStore{
		blobs: blobs, queue: queues.NewQueueClient(queueName), container: container,
		encryptionKey: key,
	}, nil
}

func (s *functionStateStore) saveJob(ctx context.Context, job discoveryJob) error {
	job.UpdatedAt = time.Now().UTC()
	return s.putEncrypted(ctx, "jobs/"+job.ID+".bin", job)
}

func (s *functionStateStore) saveDiscoveries(ctx context.Context, userID string, year int, onlyLoved bool, tracks []TrackInfo) error {
	value := struct {
		UserID    string      `json:"userId"`
		Year      int         `json:"year"`
		Filter    string      `json:"filter"`
		Tracks    []TrackInfo `json:"tracks"`
		ExpiresAt time.Time   `json:"expiresAt"`
	}{userID, year, discoveryFilter(onlyLoved), tracks, time.Now().UTC().Add(time.Hour)}
	return s.putEncrypted(ctx, discoveryStorageKey(userID, year), value)
}

func (s *functionStateStore) deleteExpired(ctx context.Context, prefix string, olderThan time.Time) error {
	pager := s.blobs.NewListBlobsFlatPager(s.container, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list expired Functions state: %w", err)
		}
		if page.Segment == nil {
			return errors.New("invalid Functions state listing")
		}
		for _, item := range page.Segment.BlobItems {
			if item == nil || item.Name == nil || !strings.HasPrefix(*item.Name, prefix) ||
				item.Properties == nil || item.Properties.LastModified == nil || item.Properties.LastModified.After(olderThan) {
				continue
			}
			if _, err := s.blobs.DeleteBlob(ctx, s.container, *item.Name, nil); err != nil {
				return fmt.Errorf("delete expired Functions state: %w", err)
			}
		}
	}
	return nil
}

func (s *functionStateStore) cleanupExpired(ctx context.Context) error {
	if err := s.deleteExpired(ctx, "jobs/", time.Now().Add(-functionJobTTL)); err != nil {
		return err
	}
	if err := s.deleteExpired(ctx, "discoveries/", time.Now().Add(-2*time.Hour)); err != nil {
		return err
	}
	return s.deleteExpired(ctx, "sessions/", time.Now().Add(-functionSessionTTL))
}

func (s *functionStateStore) runDiscovery(ctx context.Context, jobID string, onlyLoved bool, cache *resultsCache) error {
	job, err := s.loadJob(ctx, jobID)
	if err != nil {
		return err
	}
	if job.Status == "succeeded" || job.Status == "failed" {
		return nil
	}
	session, err := s.loadSession(ctx, job.SessionID)
	if err != nil {
		job.Status, job.Message = "failed", "Spotify sign-in expired before the scan could run. Sign in again and retry."
		_ = s.saveJob(ctx, job)
		return err
	}
	job.Status = "running"
	if err := s.saveJob(ctx, job); err != nil {
		return err
	}

	client := spotify.New(spotifyauth.New().Client(ctx, session.Token))
	user, err := client.CurrentUser(ctx)
	if err != nil || user.ID != job.UserID {
		job.Status, job.Message = "failed", "Could not verify the Spotify account for this scan."
		_ = s.saveJob(ctx, job)
		if err != nil {
			return fmt.Errorf("verify Spotify account for discovery job: %w", err)
		}
		return errors.New("discovery job Spotify account mismatch")
	}
	year := strconv.Itoa(job.Year)
	playlists := fetchPlaylistsForYear(ctx, client, year, user.ID, "")
	tracks := getDiscoveredTracksWithDetails(ctx, client, playlists, year, onlyLoved)
	slog.InfoContext(ctx, "discovery scan finished", "year", job.Year, "playlists", len(playlists), "tracks", len(tracks), "onlyLoved", onlyLoved)

	if token, err := client.Token(); err == nil && token != nil {
		session.Token = token
		if err := s.saveSession(ctx, job.SessionID, session); err != nil {
			return fmt.Errorf("persist refreshed Spotify token: %w", err)
		}
	}
	if err := s.saveDiscoveries(ctx, job.UserID, job.Year, onlyLoved, tracks); err != nil {
		return err
	}
	cache.set(job.UserID+":"+year, tracks, time.Hour)
	job.Status, job.Tracks = "succeeded", tracks
	return s.saveJob(ctx, job)
}
