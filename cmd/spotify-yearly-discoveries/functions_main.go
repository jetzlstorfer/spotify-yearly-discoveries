//go:build azurefunctions

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/azure/azure-functions-golang-worker/sdk"
	"github.com/azure/azure-functions-golang-worker/sdk/bindings"
	"github.com/azure/azure-functions-golang-worker/worker"
)

func main() {
	if !validFunctionRedirect(os.Getenv("REDIRECT_URI")) {
		slog.Error("REDIRECT_URI must be the canonical HTTPS origin followed by /api/callback")
		os.Exit(1)
	}
	state, err := newFunctionStateStore()
	if err != nil {
		slog.Error("initialize Azure Functions state", "err", err)
		os.Exit(1)
	}
	functionState = state
	onlyLoved, err := strconv.ParseBool(getEnvOr("ONLY_LOVED_SONGS", "true"))
	if err != nil {
		slog.Error("ONLY_LOVED_SONGS must be a boolean", "err", err)
		os.Exit(1)
	}
	cache := newResultsCache()
	sharing := &tapeSharing{
		store: mustSharedTapeStore(), catalog: newCatalogClient(), discoveries: cache, onlyLoved: onlyLoved,
	}
	site := newWebMux(onlyLoved, cache, sharing)

	app := sdk.FunctionApp()
	app.HTTP("webApi", site.ServeHTTP,
		sdk.WithRoute("{*path}"),
		sdk.WithMethods(http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodHead),
		sdk.WithAuth("anonymous"),
	)
	app.Queue("discoveryWorker", processDiscoveryMessage,
		sdk.WithQueueName(getEnvOr("DISCOVERY_QUEUE_NAME", "discovery-jobs")),
		sdk.WithConnection("AzureWebJobsStorage"),
	)
	app.Timer("cleanupState", cleanupFunctionState,
		sdk.WithSchedule("0 0 3 * * *"),
	)
	worker.Start(app)
}

func getEnvOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func mustSharedTapeStore() sharedTapeStore {
	store, err := newSharedTapeStore()
	if err != nil {
		slog.Error("initialize shared tape storage", "err", err)
		os.Exit(1)
	}
	return store
}

func validFunctionRedirect(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && raw == "https://"+u.Host+"/api/callback"
}

func processDiscoveryMessage(ctx context.Context, message bindings.QueueMessage) error {
	var queued discoveryJobMessage
	if err := json.Unmarshal(message.Body, &queued); err != nil {
		return err
	}
	if !validShareID(queued.JobID) {
		return errors.New("invalid discovery job ID in queue message")
	}
	onlyLoved, err := strconv.ParseBool(getEnvOr("ONLY_LOVED_SONGS", "true"))
	if err != nil {
		return err
	}
	if err := functionState.runDiscovery(ctx, queued.JobID, onlyLoved, newResultsCache()); err != nil {
		job, loadErr := functionState.loadJob(context.WithoutCancel(ctx), queued.JobID)
		if loadErr == nil && job.Status == "running" {
			job.Status = "failed"
			job.Message = "The Spotify scan failed. Retry loading this year."
			if saveErr := functionState.saveJob(context.WithoutCancel(ctx), job); saveErr != nil {
				return errors.Join(err, saveErr)
			}
		}
		return err
	}
	return nil
}

func cleanupFunctionState(ctx context.Context, _ bindings.TimerInfo) error {
	if err := functionState.cleanupExpired(ctx); err != nil {
		slog.ErrorContext(ctx, "could not clean up expired Functions state", "err", err)
		return err
	}
	return nil
}
