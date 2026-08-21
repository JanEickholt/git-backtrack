PREFIX ?= $(HOME)/.local

all:
	go build -o git-backtrack ./cmd/git-backtrack

install:
	mkdir -p $(PREFIX)/bin
	go build -o $(PREFIX)/bin/git-backtrack ./cmd/git-backtrack

uninstall:
	rm -f $(PREFIX)/bin/git-backtrack

run:
	./git-backtrack

clean:
	rm -f git-backtrack
