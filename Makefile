# Everything runs in Docker by default so the host needs no Go toolchain.
# NATIVE=1 runs the same commands on the host (for use inside a container).

MODULE     := github.com/alexremn/cardinalityd
# The Go toolchain version lives in the Dockerfile (ARG GO_IMAGE); read it from there.
GO_IMAGE   ?= $(shell sed -n 's/^ARG GO_IMAGE=//p' Dockerfile)
# The demo and e2e scripts run the same toolchain.
export GO_IMAGE
# The lint image and the e2e service images (demo/docker-compose.yml) are pinned
# by tag only: they never touch the released artifacts. The Go build image is
# digest-pinned in the Dockerfile.
LINT_IMAGE ?= golangci/golangci-lint:v2.15.0
# Linters of the Action's shell scripts and of the workflow files, pinned the
# same way.
SHELLCHECK_IMAGE ?= koalaman/shellcheck:v0.11.0
ACTIONLINT_IMAGE ?= rhysd/actionlint:1.7.12
# Known vulnerabilities in the code paths the module reaches.
GOVULNCHECK ?= golang.org/x/vuln/cmd/govulncheck@v1.10.0

# Hashes are cut to a fixed 12 digits: git's default abbreviation grows with
# the repository, which would change the stamped strings, and so the archives,
# of one commit as history accumulates.
VERSION ?= $(shell git describe --tags --always --dirty --abbrev=12 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo none)
# Build time = commit time, so builds of one commit are reproducible. Without
# git (e.g. an exported tree) both fall back to the Unix epoch.
EPOCH   := $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
DATE    := $(shell TZ=UTC git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo 1970-01-01T00:00:00Z)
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
SHELLCHECK := shellcheck
ACTIONLINT := actionlint
else
DOCKER := docker run --rm -v "$(CURDIR)":/src -w /src \
	-v cardinalityd-gomod:/go/pkg/mod \
	-v cardinalityd-gocache:/root/.cache/go-build \
	-e GOFLAGS=-buildvcs=false
GO_RUN   := $(DOCKER) $(GO_IMAGE)
LINT_RUN := $(DOCKER) -v cardinalityd-lintcache:/root/.cache/golangci-lint $(LINT_IMAGE)
SHELLCHECK := docker run --rm -v "$(CURDIR)":/src:ro -w /src $(SHELLCHECK_IMAGE)
ACTIONLINT := docker run --rm -v "$(CURDIR)":/src:ro -w /src $(ACTIONLINT_IMAGE)
endif

.PHONY: dist image image-check build test cover vet fmt fmt-check lint check tidy fuzz scale vuln e2e demo demo-down clean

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
check: fmt-check vet lint test test-action lint-ci

# The Action's scripts against stub gh and cardinalityd (action/test/stubs);
# every test file runs, and any failing one fails the target.
.PHONY: test-action lint-ci
test-action:
	$(GO_RUN) bash -c 'rc=0; for t in action/test/*_test.sh; do bash "$$t" || rc=1; done; exit $$rc'

lint-ci:
	$(SHELLCHECK) action/*.sh action/test/*.sh action/test/stubs/* tools/*.sh
	$(ACTIONLINT) .github/workflows/*.yml examples/*.yml

tidy:
	$(GO_RUN) go mod tidy

vuln:
	$(GO_RUN) go run $(GOVULNCHECK) ./...

# Short fuzz pass over every fuzz target; go test accepts one target per run.
fuzz:
	$(GO_RUN) sh -c 'set -e; for pkg in $$(go list ./...); do \
		list=$$(go test -list "^Fuzz" $$pkg); \
		for fn in $$(echo "$$list" | grep "^Fuzz" || true); do \
			echo "== $$pkg $$fn"; go test -run "^$$" -fuzz "^$$fn$$" -fuzztime $(FUZZTIME) $$pkg; \
		done; done'

# Every test behind the scale build tag, one package at a time so that they do
# not disturb each other's measurements: the 5M-series run against an
# in-process fake API (prints wall time and peak RSS) and the memory bounds of
# the OTLP and report readers.
scale:
	$(GO_RUN) go test -count=1 -p 1 -tags scale -run '^TestScale' -timeout 30m -v ./...

# End-to-end against real Prometheus, VictoriaMetrics, Thanos Query, Grafana
# Mimir and Cortex servers and an OpenTelemetry Collector (docker compose).
# The stack is torn down afterwards, whatever the outcome.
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

# The pull-request gate on the demo fixture, with the built binary: an
# unchanged head passes, and a head with one new unbounded label per heuristic
# fails with exit code 4. CI runs the same reports through the Action.
GATE_DIR    := bin/gate
GATE_BUDGET := demo/cardinality-budget.yaml
# The mutated fixture gains one label per heuristic. The gate must name each
# of them as new, so that it cannot pass by failing for another reason.
GATE_NEW_LABELS := 7

.PHONY: gate-reports gate
gate-reports: build-linux
	$(GO_RUN) sh -ec 'mkdir -p $(GATE_DIR); \
		go run ./tools/fixturegen -o $(GATE_DIR)/base.prom; \
		go run ./tools/fixturegen -o $(GATE_DIR)/head.prom; \
		go run ./tools/fixturegen -mutate -o $(GATE_DIR)/mutated.prom; \
		for r in base head mutated; do \
			./bin/cardinalityd-linux analyze --source scrape --target $(GATE_DIR)/$$r.prom --format json \
				> $(GATE_DIR)/$$r.json; \
		done'

gate: gate-reports
	$(GO_RUN) sh -ec 'check="./bin/cardinalityd-linux check --budget $(GATE_BUDGET) --baseline $(GATE_DIR)/base.json"; \
		$$check --report $(GATE_DIR)/head.json; \
		rc=0; $$check --report $(GATE_DIR)/mutated.json --format json > $(GATE_DIR)/mutated.check.json || rc=$$?; \
		[ $$rc -eq 4 ] || { echo "gate: the mutated head must fail with exit code 4, got $$rc"; exit 1; }; \
		n=$$(grep -c "\"rule\": \"new_label\"" $(GATE_DIR)/mutated.check.json || true); \
		[ "$$n" -eq $(GATE_NEW_LABELS) ] || { echo "gate: want $(GATE_NEW_LABELS) new_label violations, got $$n"; exit 1; }; \
		echo "gate: the unchanged head passed; the mutated head failed with exit code 4 and $$n new_label violations"'

# Release archives + checksums.txt in dist/, byte-for-byte reproducible for a
# given commit and VERSION (sorted entries, fixed mtime/owner/mode, gzip -n).
# tar and gzip run as separate steps, not a pipe: sh has no pipefail, so a
# failing tar on the left of a pipe would still leave a checksummed archive.
# The container has no zip(1); python3 writes the Windows archive instead.
DIST_VERSION = $(patsubst v%,%,$(VERSION))

define ZIP_PY
import sys, time, zipfile
out, stage, epoch = sys.argv[1:4]
when = time.gmtime(max(int(epoch), 315532800))[:6]  # zip cannot store dates before 1980
with zipfile.ZipFile(out, 'w') as z:
    for name in sorted(['LICENSE', 'NOTICE', 'README.md', 'cardinalityd.exe']):
        info = zipfile.ZipInfo(name, when)
        info.compress_type = zipfile.ZIP_DEFLATED
        info.create_system = 3
        info.external_attr = (0o755 if name.endswith('.exe') else 0o644) << 16
        z.writestr(info, open(stage + '/' + name, 'rb').read())
endef
export ZIP_PY

dist:
	rm -rf dist && mkdir dist
	$(GO_RUN) env LDFLAGS='$(LDFLAGS)' VER='$(DIST_VERSION)' EPOCH='$(EPOCH)' ZIP_PY="$$ZIP_PY" \
		TZ=UTC LC_ALL=C CGO_ENABLED=0 \
		sh -ec 'for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do \
			os=$${t%/*}; arch=$${t#*/}; name=cardinalityd_$${VER}_$${os}_$${arch}; \
			bin=cardinalityd; [ $$os = windows ] && bin=cardinalityd.exe; \
			stage=$$(mktemp -d); \
			GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$$LDFLAGS" -o $$stage/$$bin ./cmd/cardinalityd; \
			cp LICENSE NOTICE README.md $$stage/; \
			chmod 644 $$stage/LICENSE $$stage/NOTICE $$stage/README.md; chmod 755 $$stage/$$bin; \
			if [ $$os = windows ]; then \
				python3 -I -c "$$ZIP_PY" dist/$$name.zip $$stage $$EPOCH; \
			else \
				tar -C $$stage --sort=name --mtime=@$$EPOCH --owner=0 --group=0 --numeric-owner --format=gnu \
					-cf $$stage.tar $$bin LICENSE NOTICE README.md; \
				gzip -9nc $$stage.tar > dist/$$name.tar.gz; \
			fi; \
		done; \
		cd dist && sha256sum *.tar.gz *.zip > checksums.txt'

IMAGE_TAGS  ?= cardinalityd:$(VERSION)
IMAGE_FLAGS ?= --load

# Host-platform image by default. The release workflow overrides IMAGE_TAGS and
# IMAGE_FLAGS (--platform ... --push), so the build args are defined once.
image:
	docker buildx build $(IMAGE_FLAGS) $(addprefix -t ,$(IMAGE_TAGS)) \
		--build-arg GO_IMAGE=$(GO_IMAGE) --build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) .

# Smoke test of the built image: the stamped version, a clean report from a
# stdin scrape (--strict exits 3 on any warning), and a numeric non-root user
# (the image has no shell, so read the user from the config).
image-check:
	@set -eu; img=cardinalityd:$(VERSION); \
	out=$$(docker run --rm $$img --version); echo "$$out"; \
	case "$$out" in "cardinalityd $(VERSION) "*) ;; *) echo "image-check: --version does not print $(VERSION)"; exit 1;; esac; \
	rep=$$(printf '# TYPE up gauge\nup{job="a"} 1\nup{job="b"} 1\n' | \
		docker run --rm -i $$img analyze --source scrape --target - --format json --strict); \
	echo "$$rep"; \
	for want in '"name": "up"' '"warnings": []'; do \
		printf '%s\n' "$$rep" | grep -qF "$$want" || { echo "image-check: report lacks $$want"; exit 1; }; \
	done; \
	u=$$(docker image inspect --format '{{.Config.User}}' $$img); echo "image user: $$u"; \
	printf '%s\n' "$$u" | grep -Eq '^[1-9][0-9]*(:[1-9][0-9]*)?$$' || { echo "image-check: user must be numeric and not root"; exit 1; }

clean:
	rm -rf bin dist coverage.txt
