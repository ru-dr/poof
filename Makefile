.PHONY: run build test fmt up down logs

# local: point SEARXNG_URL at any searxng with json enabled, and set one model key
run:
	go run ./cmd/poof

VERSION ?= 0.1.0

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X poof/internal/server.Version=$(VERSION)" -o bin/poof ./cmd/poof

test:
	go vet ./...
	go test ./...
	node --test web/tests/*.test.js

fmt:
	gofmt -w cmd internal web

up:
	docker compose -f deploy/compose.yml up -d --build

down:
	docker compose -f deploy/compose.yml down

logs:
	docker compose -f deploy/compose.yml logs -f poof
