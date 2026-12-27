export GOWORK=off
export CGO_ENABLED=0

.PHONY: test build lint generate check
build:
	go build ./...
lint:
	go vet ./...
test:
	go test -count=1 ./...
generate:
	go run ./hack/generate
check:
	go run ./hack/generate -check
