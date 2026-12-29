ROOT := ../..
BIN_DIR ?= $(ROOT)/.bin
PNPM ?= pnpm
UI_BUILD_MODE ?= production
UI_ASSET_REF ?= HEAD

.PHONY: build install lint test ui-build ui-install ui-fetch ui-cache

build:
	mkdir -p $(BIN_DIR)
	@set -e; \
		pin=$$(go run ./internal/webassetprep); \
		test -n "$$pin"; \
		go build -trimpath -ldflags "$(LDFLAGS) -X github.com/flanksource/commons-db/cmd/query/www.localAssetPin=$$pin" -o $(BIN_DIR)/query .

install:
	@set -e; \
		pin=$$(go run ./internal/webassetprep); \
		test -n "$$pin"; \
		go install -trimpath -ldflags "$(LDFLAGS) -X github.com/flanksource/commons-db/cmd/query/www.localAssetPin=$$pin" .
	@bin=$$(go env GOBIN); ln -sf query "$${bin:-$$(go env GOPATH | cut -d: -f1)/bin}/fixture-projection"

lint:
	go vet ./...
	$(PNPM) --dir www typecheck

test:
	go test ./...
	$(PNPM) --dir www test

ui-build:
	$(PNPM) --dir www build --mode $(UI_BUILD_MODE)

ui-install:
	$(PNPM) --dir www install --frozen-lockfile

ui-fetch:
	@PNPM="$(PNPM)" node $(ROOT)/.github/scripts/query-assets.mjs fetch "$(UI_ASSET_REF)"

ui-cache:
	@go run ./internal/webassetprep
