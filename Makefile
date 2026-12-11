.PHONY: build dist test check fmt dev-server dev-server-stop dev-run clean

build:
	go build -o bin/ ./cmd/...

test:
	go test -race ./...

# Everything that should pass before committing.
check:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...
	go test -race ./...

fmt:
	gofmt -w .

dev-server:
	docker compose -f dev/docker-compose.yml up -d

dev-server-stop:
	docker compose -f dev/docker-compose.yml down

# Uses dev/config.dev.local.toml (git-ignored, for your own endpoints) if present.
DEV_CONFIG := $(firstword $(wildcard dev/config.dev.local.toml) dev/config.dev.toml)

dev-run: build
	./bin/ircbot -config $(DEV_CONFIG)

# Static linux/amd64 package for another machine (e.g. a homelab server).
# -trimpath keeps local file paths (and thus the login name) out of the binary.
DIST := dist/ircbot-linux-amd64
dist:
	rm -rf $(DIST) $(DIST).tar.gz
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(DIST)/ ./cmd/...
	cp config.example.toml README.md $(DIST)/
	tar -C dist -czf $(DIST).tar.gz ircbot-linux-amd64
	@echo "built $(DIST).tar.gz"

clean:
	rm -rf bin/ dist/
