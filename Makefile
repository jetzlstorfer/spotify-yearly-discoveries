include .env
export

.PHONY: token run build serve open-browser lint test-web

token:
	go run ./cmd/get-token

run:
	go run ./cmd/spotify-yearly-discoveries

build:
	go build -o spotify-yearly-discoveries ./cmd/spotify-yearly-discoveries

serve:
	go run ./cmd/spotify-yearly-discoveries -web

open-playlist:
	python3 -m webbrowser https://open.spotify.com/playlist/$(PLAYLIST_ID)

lint:
	golangci-lint run ./...
	golangci-lint run --build-tags azurefunctions ./cmd/spotify-yearly-discoveries

test-web:
	node --test cmd/spotify-yearly-discoveries/web/*.test.cjs legacy/bridge.test.cjs
