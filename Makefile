BINARY ?= bin/ph
GO ?= go
PREFIX ?= $(HOME)/.local
SKILL_DIR ?= $(HOME)/.config/opencode/skills/pinhole

.PHONY: all build install uninstall test test-integration lint fmt tidy clean

all: build

build:
	@mkdir -p $(dir $(BINARY))
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BINARY) ./cmd/pinhole

install: build
	install -Dm755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/ph
	install -Dm644 SKILL.md $(DESTDIR)$(SKILL_DIR)/SKILL.md

uninstall:
	rm -f $(DESTDIR)$(PREFIX)/bin/ph
	rm -f $(DESTDIR)$(SKILL_DIR)/SKILL.md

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

clean:
	rm -rf bin
