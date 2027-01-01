ROOT := ../..
BIN_DIR ?= $(ROOT)/.bin
PNPM ?= pnpm
.DEFAULT_GOAL := build
.PHONY: build compile install ui lint test

build: ui compile

compile:
	mkdir -p $(BIN_DIR)
	go build -trimpath -o $(BIN_DIR)/gitwatch .

install: ui
	go install -trimpath .

ui:
	$(PNPM) --dir www install --frozen-lockfile
	$(PNPM) --dir www build

lint:
	go vet ./...
	$(PNPM) --dir www typecheck

test:
	go test ./...
	$(PNPM) --dir www test
