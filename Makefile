BINARY := hermets-gatekeeper
VERSION ?= dev
GO ?= go
DOCKER ?= docker
GO_IMAGE ?= golang:1.27.4
DOCKER_ARGS ?=

.PHONY: build test vet fmt release release-rga docker-test docker-release docker-build clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/$(BINARY) ./cmd/$(BINARY)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

release:
	VERSION="$(VERSION)" ./scripts/build-release.sh

release-rga:
	./scripts/build-rga.sh

docker-test:
	$(DOCKER) run --rm -v "$(CURDIR)":/src -w /src $(DOCKER_ARGS) $(GO_IMAGE) go test ./...

docker-release:
	$(DOCKER) run --rm -v "$(CURDIR)":/src -w /src -e VERSION="$(VERSION)" $(DOCKER_ARGS) $(GO_IMAGE) ./scripts/build-release.sh

docker-build:
	$(DOCKER) build --build-arg VERSION="$(VERSION)" -t $(BINARY):$(VERSION) .

clean:
	rm -rf bin dist
