.PHONY: build test check fmt dev-server dev-server-stop dev-run clean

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

clean:
	rm -rf bin/
