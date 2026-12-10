package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/zmb3/spotify/v2"
)

var blobContainerNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func newSharedTapeStore() (sharedTapeStore, error) {
	endpoint := os.Getenv("SHARE_BLOB_ENDPOINT")
	if endpoint == "" {
		directory := os.Getenv("SHARE_DATA_DIR")
		if directory == "" {
			directory = filepath.Join(".data", "shares")
		}
		return newTapeStore(directory)
	}
	accountURL, err := url.Parse(endpoint)
	if err != nil || accountURL.Scheme != "https" || accountURL.Host == "" || accountURL.User != nil ||
		accountURL.RawQuery != "" || accountURL.Fragment != "" || (accountURL.Path != "" && accountURL.Path != "/") {
		return nil, errors.New("SHARE_BLOB_ENDPOINT must be an HTTPS account endpoint without credentials, a container path, or a query")
	}
	container := os.Getenv("SHARE_BLOB_CONTAINER")
	if container == "" {
		container = "tapes"
	}
	if len(container) < 3 || len(container) > 63 || !blobContainerNamePattern.MatchString(container) {
		return nil, errors.New("SHARE_BLOB_CONTAINER must be a valid Azure blob container name")
	}
	clientID := os.Getenv("AZURE_CLIENT_ID")
	if clientID == "" {
		return nil, errors.New("AZURE_CLIENT_ID is required for shared tape managed identity authentication")
	}
	options := azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: 2, TryTimeout: 15 * time.Second}}
	credential, err := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{
		ID: azidentity.ClientID(clientID), ClientOptions: options,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize shared tape managed identity: %w", err)
	}
	client, err := azblob.NewClient(endpoint, credential, &azblob.ClientOptions{ClientOptions: options})
	if err != nil {
		return nil, fmt.Errorf("initialize shared tape blob client: %w", err)
	}
	return &blobTapeStore{client: client, container: container}, nil
}

type blobTapeStore struct {
	client    *azblob.Client
	container string
}

func (s *blobTapeStore) create(ctx context.Context, owner string, year int, ids []spotify.ID) (sharedTape, error) {
	tape := newSharedTape(owner, year, ids)
	data, err := json.Marshal(tape)
	if err != nil {
		return sharedTape{}, err
	}
	contentType := "application/json"
	absent := azcore.ETag("*")
	_, err = s.client.UploadBuffer(ctx, s.container, tape.ID+".json", data, &azblob.UploadBufferOptions{
		HTTPHeaders: &blob.HTTPHeaders{BlobContentType: &contentType},
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &absent},
		},
	})
	if err != nil {
		return sharedTape{}, fmt.Errorf("create shared tape blob: %w", err)
	}
	return tape, nil
}

func (s *blobTapeStore) read(ctx context.Context, id string) (sharedTape, *azcore.ETag, error) {
	if !validShareID(id) {
		return sharedTape{}, nil, os.ErrNotExist
	}
	response, err := s.client.DownloadStream(ctx, s.container, id+".json", nil)
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return sharedTape{}, nil, os.ErrNotExist
		}
		return sharedTape{}, nil, fmt.Errorf("read shared tape blob: %w", err)
	}
	const maxRecordBytes = 256 * 1024
	data, readErr := io.ReadAll(io.LimitReader(response.Body, maxRecordBytes+1))
	if err := errors.Join(readErr, response.Body.Close()); err != nil {
		return sharedTape{}, nil, err
	}
	if len(data) > maxRecordBytes {
		return sharedTape{}, nil, errors.New("shared tape blob exceeds the record size limit")
	}
	tape, err := decodeSharedTape(id, data)
	return tape, response.ETag, err
}

func (s *blobTapeStore) get(ctx context.Context, id string) (sharedTape, error) {
	tape, _, err := s.read(ctx, id)
	return tape, err
}

func (s *blobTapeStore) list(ctx context.Context, owner string) ([]sharedTape, error) {
	tapes := []sharedTape{}
	pager := s.client.NewListBlobsFlatPager(s.container, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list shared tape blobs: %w", err)
		}
		if page.Segment == nil {
			return nil, errors.New("invalid shared tape blob listing")
		}
		for _, item := range page.Segment.BlobItems {
			if item == nil || item.Name == nil {
				return nil, errors.New("shared tape blob listing is missing a name")
			}
			if !strings.HasSuffix(*item.Name, ".json") {
				continue
			}
			id := strings.TrimSuffix(*item.Name, ".json")
			if !validShareID(id) {
				return nil, errors.New("invalid shared tape blob name")
			}
			tape, err := s.get(ctx, id)
			if errors.Is(err, os.ErrNotExist) {
				continue // A concurrent revocation can remove a listed tape.
			}
			if err != nil {
				return nil, err
			}
			if tape.Owner == owner {
				tapes = append(tapes, tape)
			}
		}
	}
	slices.SortFunc(tapes, func(a, b sharedTape) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return tapes, nil
}

func (s *blobTapeStore) revoke(ctx context.Context, id, owner string) error {
	tape, etag, err := s.read(ctx, id)
	if err != nil {
		return err
	}
	if tape.Owner != owner {
		return os.ErrNotExist
	}
	if etag == nil || *etag == "" {
		return errors.New("shared tape blob is missing its ETag")
	}
	_, err = s.client.DeleteBlob(ctx, s.container, id+".json", &azblob.DeleteBlobOptions{
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: etag},
		},
	})
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return os.ErrNotExist
	}
	if err != nil {
		return fmt.Errorf("revoke shared tape blob: %w", err)
	}
	return nil
}
