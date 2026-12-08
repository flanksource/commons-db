ROOT := ../..
BIN_DIR ?= $(ROOT)/.bin
PNPM ?= pnpm
UI_BUILD_MODE ?= production
UI_ASSET_REF ?= HEAD

.PHONY: build install lint test ui-build ui-install ui-fetch

build:
	mkdir -p $(BIN_DIR)
	go build -trimpath -o $(BIN_DIR)/query .

install:
	go install -trimpath .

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
