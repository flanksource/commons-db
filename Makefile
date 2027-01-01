GO_MODULES := . plugin recordstore recordstore/parquet recordstore/duckdb tracing cmd/query cmd/gitwatch git/comments curl cmd/fcurl

.PHONY: build install tidy tidy-check wasm onepassword onepassword-core

build install:
	$(MAKE) -C cmd/query $@

tidy:
	$(if $(filter cmd/fcurl,$(GO_MODULES)),$(MAKE) -C cmd/fcurl $@)
	@for dir in $(filter-out cmd/fcurl,$(GO_MODULES)); do \
		echo "go mod tidy: $$dir"; \
		(cd $$dir && go mod tidy) || exit 1; \
	done

tidy-check:
	$(if $(filter cmd/fcurl,$(GO_MODULES)),$(MAKE) -C cmd/fcurl $@)
	@for dir in $(filter-out cmd/fcurl,$(GO_MODULES)); do \
		echo "go mod tidy -diff: $$dir"; \
		(cd $$dir && GOWORK=off go mod tidy -diff) || exit 1; \
	done

# The packages that build for GOOS=js GOARCH=wasm, and what a program with all of
# them may weigh. A client-go clientset, gomplate or a telemetry exporter alone goes past it.
WASM_PACKAGES := ./types ./models ./context ./connection ./connection/crd ./connection/inject ./connection/store ./secret/keeper
WASM_MAX_BYTES := 40000000

# Node runs the tests. They get a short environment: a js/wasm program has 12 KB
# for its arguments and environment together.
wasm:
	@deps=$$(GOOS=js GOARCH=wasm go list -deps ./k8s/light) || exit 1; \
	case "$$deps" in *k8s.io/client-go*) echo "k8s/light must stay independent of client-go"; exit 1;; esac
	GOOS=js GOARCH=wasm go build $(WASM_PACKAGES)
	GOOS=js GOARCH=wasm go vet ./internal/wasmtest/...
	mkdir -p .tmp
	GOOS=js GOARCH=wasm go build -trimpath -ldflags='-s -w' -o .tmp/worker.wasm ./internal/wasmtest/worker
	@size=$$(wc -c < .tmp/worker.wasm); echo "js/wasm: $$size bytes, at most $(WASM_MAX_BYTES)"; test $$size -le $(WASM_MAX_BYTES)
	GOOS=js GOARCH=wasm go test -c -o .tmp/wasmtest.wasm ./internal/wasmtest
	env -i PATH="$$PATH" "$$(go env GOROOT)/lib/wasm/go_js_wasm_exec" .tmp/wasmtest.wasm -test.v
	env -i PATH="$$PATH" bash -c 'exec -a worker node "$$0" "$$@"' "$$(go env GOROOT)/lib/wasm/wasm_exec_node.js" .tmp/wasmtest.wasm -test.v -test.run Fetch

# The two builds that carry 1Password's core. The default one runs op, and the
# ordinary suite covers it.
onepassword:
	go vet -tags onepassword_bundled ./context
	go vet -tags onepassword_sideload ./context
	go test -count=1 -tags onepassword_bundled ./context
	go test -count=1 -tags onepassword_sideload ./context

# Copies out of the SDK in go.mod the core that an onepassword_sideload build runs.
ONEPASSWORD_CORE ?= .tmp/onepassword-core.wasm
onepassword-core:
	go mod download github.com/1password/onepassword-sdk-go
	mkdir -p "$(dir $(ONEPASSWORD_CORE))"
	install -m 0644 "$$(go list -m -f '{{.Dir}}' github.com/1password/onepassword-sdk-go)/internal/wasm/core.wasm" "$(ONEPASSWORD_CORE)"
