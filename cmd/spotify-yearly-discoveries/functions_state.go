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
	"os"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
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
		return functionSession{}, errors.New("session is expired or invalid")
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
		// Functions queue triggers decode message text as base64 and poison anything else.
		_, err = s.queue.EnqueueMessage(ctx, base64.StdEncoding.EncodeToString(message), nil)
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

func discoveryStorageKey(userID string, year int) string {
	return fmt.Sprintf("discoveries/%s-%d.bin", tapeOwner(userID), year)
}

func discoveryFilter(onlyLoved bool) string {
	if onlyLoved {
		return "saved-only"
	}
	return "all-songs"
}

func (s *functionStateStore) loadDiscoveries(ctx context.Context, userID string, year int, onlyLoved bool) ([]TrackInfo, error) {
	var value struct {
		UserID    string      `json:"userId"`
		Year      int         `json:"year"`
		Filter    string      `json:"filter"`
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
	// A tape scanned with another library filter, or before the filter was
	// recorded, must be rescanned rather than served.
	if value.Filter != discoveryFilter(onlyLoved) {
		return nil, os.ErrNotExist
	}
	// An empty tape is never served from the cache, so a failed or partial scan
	// cannot keep the user on a blank tape for the cache lifetime.
	if len(value.Tracks) == 0 {
		return nil, os.ErrNotExist
	}
	return value.Tracks, nil
}

func jobResponse(job discoveryJob) discoveryJobResponse {
	return discoveryJobResponse{JobID: job.ID, Status: job.Status, Tracks: job.Tracks, Message: job.Message}
}
