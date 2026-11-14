# Everything runs in Docker by default so the host needs no Go toolchain.
# NATIVE=1 runs the same commands on the host (for use inside a container).

MODULE     := github.com/alexremn/cardinalityd
GO_IMAGE   ?= golang:1.27.4-bookworm
LINT_IMAGE ?= golangci/golangci-lint:v2.15.0

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X $(MODULE)/internal/buildinfo.Version=$(VERSION) \
	-X $(MODULE)/internal/buildinfo.Commit=$(COMMIT) \
	-X $(MODULE)/internal/buildinfo.Date=$(DATE)

# Build for the host platform even though the compiler runs in a Linux container.
GOOS   ?= $(shell uname -s | tr '[:upper:]' '[:lower:]')
GOARCH ?= $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')

# Narrow a run: make check PKG=./internal/analyze/... FMT_PATH=internal/analyze
#               make test PKG=./internal/analyze/... RUN=TestEntropy
PKG ?= ./...
RUN ?=
FMT_PATH ?= .
FUZZTIME ?= 20s
COVER_MIN ?= 80

ifdef NATIVE
GO_RUN   :=
LINT_RUN :=
else
DOCKER := docker run --rm -v "$(CURDIR)":/src -w /src \
	-v cardinalityd-gomod:/go/pkg/mod \
	-v cardinalityd-gocache:/root/.cache/go-build \
	-e GOFLAGS=-buildvcs=false
GO_RUN   := $(DOCKER) $(GO_IMAGE)
LINT_RUN := $(DOCKER) -v cardinalityd-lintcache:/root/.cache/golangci-lint $(LINT_IMAGE)
endif

.PHONY: build test cover vet fmt fmt-check lint check tidy fuzz scale e2e demo demo-down clean

build:
	$(GO_RUN) env CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) \
		go build -trimpath -ldflags '$(LDFLAGS)' -o bin/cardinalityd ./cmd/cardinalityd

test:
	$(GO_RUN) go test -race -count=1 $(if $(RUN),-run '$(RUN)') $(PKG)

cover:
	$(GO_RUN) sh -c 'go test -race -count=1 -coverprofile=coverage.txt ./... && \
		go tool cover -func=coverage.txt | awk -v min=$(COVER_MIN) \
		"/^total:/ { sub(\"%\", \"\", \$$3); printf \"coverage: %s%% (floor %s%%)\n\", \$$3, min; exit (\$$3 + 0 < min + 0) }"'

vet:
	$(GO_RUN) go vet $(PKG)

fmt:
	$(GO_RUN) gofmt -w $(FMT_PATH)

fmt-check:
	$(GO_RUN) sh -c 'out=$$(gofmt -l $(FMT_PATH)) || exit 1; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi'

lint:
	$(LINT_RUN) golangci-lint run $(PKG)

# The gate for every commit.
check: fmt-check vet lint test

tidy:
	$(GO_RUN) go mod tidy

# Short fuzz pass over every fuzz target; go test accepts one target per run.
fuzz:
	$(GO_RUN) sh -c 'set -e; for pkg in $$(go list ./...); do \
		list=$$(go test -list "^Fuzz" $$pkg); \
		for fn in $$(echo "$$list" | grep "^Fuzz" || true); do \
			echo "== $$pkg $$fn"; go test -run "^$$" -fuzz "^$$fn$$" -fuzztime $(FUZZTIME) $$pkg; \
		done; done'

# 5M-series run against an in-process fake API; prints wall time and peak RSS.
scale:
	$(GO_RUN) go test -count=1 -tags scale -run TestScale -timeout 15m -v ./internal/cli/

# End-to-end against a real Prometheus and a real VictoriaMetrics (docker
# compose). The stack is torn down afterwards, whatever the outcome.
e2e: build-linux
	./demo/e2e.sh

demo: build-linux
	./demo/demo.sh

# Sweeps the stack after an interrupted run.
demo-down:
	docker compose -f demo/docker-compose.yml --profile tool --profile test down -v --remove-orphans

.PHONY: build-linux
build-linux:
	$(GO_RUN) env CGO_ENABLED=0 GOOS=linux \
		go build -trimpath -ldflags '$(LDFLAGS)' -o bin/cardinalityd-linux ./cmd/cardinalityd

clean:
	rm -rf bin dist coverage.txt
