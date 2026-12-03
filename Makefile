BINARY ?= bin/ph
GO ?= go

.PHONY: all build test test-integration lint fmt tidy docker clean

all: build

build:
	@mkdir -p $(dir $(BINARY))
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BINARY) ./cmd/pinhole

test:
	$(GO) test ./...

test-integration:
	$(GO) test -tags integration -count=1 ./...

lint:
	$(GO) vet ./...
	$(GO) vet -tags integration ./...
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }

fmt:
	gofmt -w .

tidy:
	$(GO) mod tidy

docker:
	docker build -t pinhole:dev .

clean:
	rm -rf bin
