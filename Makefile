PREFIX ?= $(HOME)/.local
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X main.commit=$(COMMIT) -X main.date=$(DATE)

all:
	go build -ldflags "$(LDFLAGS)" -o git-backtrack ./cmd/git-backtrack

install: all
	mkdir -p $(PREFIX)/bin
	install -m 755 git-backtrack $(PREFIX)/bin/git-backtrack

uninstall:
	rm -f $(PREFIX)/bin/git-backtrack

run:
	./git-backtrack

clean:
	rm -f git-backtrack
