export CGO_ENABLED=0
.DEFAULT_GOAL := build
export GOWORK=$(CURDIR)/.tmp/go.work
.PHONY: build compile lint test ui tidy tidy-check workspace

workspace: .tmp/go.work
	go work edit -replace=github.com/flanksource/commons-db/curl=../../../curl

.tmp/go.work:
	mkdir -p .tmp
	GOWORK=off go -C .tmp work init ..

ui:
	pnpm --dir www install --frozen-lockfile
	pnpm --dir www build

build: ui
	$(MAKE) compile

compile: workspace
	mkdir -p ../../.tmp/bin
	go build -o ../../.tmp/bin/fcurl$(shell go env GOEXE) .

test: workspace
	go test -count=1 ./...
	pnpm --dir www test

lint: workspace
	go vet ./...
	pnpm --dir www typecheck

# Tidy against the local sibling before the corresponding release tag exists.
tidy tidy-check:
	mkdir -p .tmp
	cp go.mod .tmp/deps.mod
	GOWORK=off go mod edit -modfile=.tmp/deps.mod -replace=github.com/flanksource/commons-db/curl=../../curl
	GOWORK=off go mod tidy -modfile=.tmp/deps.mod
	GOWORK=off go mod edit -modfile=.tmp/deps.mod -dropreplace=github.com/flanksource/commons-db/curl
	$(if $(filter tidy,$@),cp .tmp/deps.mod go.mod,diff -u go.mod .tmp/deps.mod)
	$(if $(filter tidy,$@),cp .tmp/deps.sum go.sum,diff -u go.sum .tmp/deps.sum)
