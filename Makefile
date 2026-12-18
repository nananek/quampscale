GO ?= go

.PHONY: build test vet coverage clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/quampscale ./cmd/quampscale

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

coverage:
	$(GO) test -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out

clean:
	rm -rf bin coverage.out
