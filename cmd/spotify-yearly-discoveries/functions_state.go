package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
	"golang.org/x/oauth2"
)

const (
	functionSessionTTL = 30 * 24 * time.Hour
	functionJobTTL     = 24 * time.Hour
)

type functionSession struct {
	UserID    string        `json:"userId"`
	Token     *oauth2.Token `json:"token"`
	ExpiresAt time.Time     `json:"expiresAt"`
}

type discoveryJob struct {
	ID        string      `json:"id"`
	UserID    string      `json:"userId"`
	SessionID string      `json:"sessionId"`
	Year      int         `json:"year"`
	Status    string      `json:"status"`
	Tracks    []TrackInfo `json:"tracks,omitempty"`
	Message   string      `json:"message,omitempty"`
	UpdatedAt time.Time   `json:"updatedAt"`
	ExpiresAt time.Time   `json:"expiresAt"`
}

type discoveryJobMessage struct {
	JobID string `json:"jobId"`
}

type discoveryJobResponse struct {
	JobID   string      `json:"jobId,omitempty"`
	Status  string      `json:"status"`
	Tracks  []TrackInfo `json:"tracks,omitempty"`
	Message string      `json:"message,omitempty"`
}

type functionStateStore struct {
	blobs         *azblob.Client
	queue         *azqueue.QueueClient
	container     string
	encryptionKey []byte
}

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
	container := os.Getenv("FUNCTION_STATE_CONTAINER")
	if container == "" {
		container = "function-state"
	}
	queueName := os.Getenv("DISCOVERY_QUEUE_NAME")
	if queueName == "" {
		queueName = "discovery-jobs"
	}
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

func (s *functionStateStore) seal(plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.encryptionKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return append(nonce, aead.Seal(nil, nonce, plain, nil)...), nil
}

func (s *functionStateStore) unseal(sealed []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.encryptionKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("encrypted Functions state is truncated")
	}
	nonce, ciphertext := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	return aead.Open(nil, nonce, ciphertext, nil)
}

func (s *functionStateStore) putEncrypted(ctx context.Context, name string, value any) error {
	plain, err := json.Marshal(value)
	if err != nil {
		return err
	}
	sealed, err := s.seal(plain)
	if err != nil {
		return err
	}
	contentType := "application/octet-stream"
	_, err = s.blobs.UploadBuffer(ctx, s.container, name, sealed, &azblob.UploadBufferOptions{
		HTTPHeaders: &blob.HTTPHeaders{BlobContentType: &contentType},
	})
	if err != nil {
		return fmt.Errorf("write encrypted Functions state: %w", err)
	}
	return nil
}

func (s *functionStateStore) getEncrypted(ctx context.Context, name string, value any) error {
	response, err := s.blobs.DownloadStream(ctx, s.container, name, nil)
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return os.ErrNotExist
		}
		return fmt.Errorf("read Functions state: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	closeErr := response.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return err
	}
	if len(data) >= 4<<20 {
		return errors.New("encrypted Functions state exceeds the record size limit")
	}
	plain, err := s.unseal(data)
	if err != nil {
		return fmt.Errorf("decrypt Functions state: %w", err)
	}
	if err := json.Unmarshal(plain, value); err != nil {
		return fmt.Errorf("decode Functions state: %w", err)
	}
	return nil
}

func (s *functionStateStore) saveSession(ctx context.Context, id string, value functionSession) error {
	return s.putEncrypted(ctx, "sessions/"+id+".bin", value)
}

func (s *functionStateStore) loadSession(ctx context.Context, id string) (functionSession, error) {
	var value functionSession
	err := s.getEncrypted(ctx, "sessions/"+id+".bin", &value)
	if err != nil {
		return functionSession{}, err
	}
	if value.ExpiresAt.Before(time.Now()) || value.UserID == "" || value.Token == nil || value.Token.AccessToken == "" {
		return functionSession{}, errors.New("Functions session is expired or invalid")
	}
	return value, nil
}

func (s *functionStateStore) deleteSession(ctx context.Context, id string) error {
	_, err := s.blobs.DeleteBlob(ctx, s.container, "sessions/"+id+".bin", nil)
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete Functions session: %w", err)
	}
	return nil
}

func (s *functionStateStore) enqueueDiscovery(ctx context.Context, userID, sessionID string, year int) (discoveryJob, error) {
	now := time.Now().UTC()
	job := discoveryJob{
		ID: generateRandom(), UserID: userID, SessionID: sessionID, Year: year,
		Status: "queued", UpdatedAt: now, ExpiresAt: now.Add(functionJobTTL),
	}
	if err := s.putEncrypted(ctx, "jobs/"+job.ID+".bin", job); err != nil {
		return discoveryJob{}, err
	}
	message, err := json.Marshal(discoveryJobMessage{JobID: job.ID})
	if err == nil {
		_, err = s.queue.EnqueueMessage(ctx, string(message), nil)
	}
	if err != nil {
		_, deleteErr := s.blobs.DeleteBlob(ctx, s.container, "jobs/"+job.ID+".bin", nil)
		return discoveryJob{}, errors.Join(fmt.Errorf("enqueue discovery job: %w", err), deleteErr)
	}
	return job, nil
}

func (s *functionStateStore) loadJob(ctx context.Context, id string) (discoveryJob, error) {
	if !validShareID(id) {
		return discoveryJob{}, os.ErrNotExist
	}
	var job discoveryJob
	if err := s.getEncrypted(ctx, "jobs/"+id+".bin", &job); err != nil {
		return discoveryJob{}, err
	}
	if job.ID != id {
		return discoveryJob{}, errors.New("discovery job ID does not match its storage key")
	}
	if job.ExpiresAt.Before(time.Now()) {
		return discoveryJob{}, os.ErrNotExist
	}
	return job, nil
}

func (s *functionStateStore) saveJob(ctx context.Context, job discoveryJob) error {
	job.UpdatedAt = time.Now().UTC()
	return s.putEncrypted(ctx, "jobs/"+job.ID+".bin", job)
}

func discoveryStorageKey(userID string, year int) string {
	return fmt.Sprintf("discoveries/%s-%d.bin", tapeOwner(userID), year)
}

func (s *functionStateStore) saveDiscoveries(ctx context.Context, userID string, year int, tracks []TrackInfo) error {
	value := struct {
		UserID    string      `json:"userId"`
		Year      int         `json:"year"`
		Tracks    []TrackInfo `json:"tracks"`
		ExpiresAt time.Time   `json:"expiresAt"`
	}{userID, year, tracks, time.Now().UTC().Add(time.Hour)}
	return s.putEncrypted(ctx, discoveryStorageKey(userID, year), value)
}

func (s *functionStateStore) loadDiscoveries(ctx context.Context, userID string, year int) ([]TrackInfo, error) {
	var value struct {
		UserID    string      `json:"userId"`
		Year      int         `json:"year"`
		Tracks    []TrackInfo `json:"tracks"`
		ExpiresAt time.Time   `json:"expiresAt"`
	}
	if err := s.getEncrypted(ctx, discoveryStorageKey(userID, year), &value); err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	if value.ExpiresAt.Before(time.Now()) {
		return nil, os.ErrNotExist
	}
	if value.UserID != userID || value.Year != year || value.Tracks == nil {
		return nil, errors.New("cached discovery result is invalid")
	}
	return value.Tracks, nil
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

func jobResponse(job discoveryJob) discoveryJobResponse {
	return discoveryJobResponse{JobID: job.ID, Status: job.Status, Tracks: job.Tracks, Message: job.Message}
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

	if token, err := client.Token(); err == nil && token != nil {
		session.Token = token
		if err := s.saveSession(ctx, job.SessionID, session); err != nil {
			return fmt.Errorf("persist refreshed Spotify token: %w", err)
		}
	}
	if err := s.saveDiscoveries(ctx, job.UserID, job.Year, tracks); err != nil {
		return err
	}
	cache.set(job.UserID+":"+year, tracks, time.Hour)
	job.Status, job.Tracks = "succeeded", tracks
	return s.saveJob(ctx, job)
}
