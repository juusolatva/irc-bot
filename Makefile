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

dev-run: build
	./bin/ircbot -config dev/config.dev.toml

clean:
	rm -rf bin/
