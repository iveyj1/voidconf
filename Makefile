PREFIX ?= $(HOME)/.local

voidconf: $(shell find . -name '*.go' -o -name '*.toml') go.mod
	go build -o $@ .

test:
	go vet ./... && go test ./...

install: voidconf
	install -Dm755 voidconf $(PREFIX)/bin/voidconf

.PHONY: test install
