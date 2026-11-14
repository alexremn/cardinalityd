#!/usr/bin/env bash
# Shared by demo.sh and e2e.sh: bring the stack up with a generated fixture,
# wait until both backends hold it, and always tear it down.

set -euo pipefail

DEMO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "$DEMO_DIR/.." && pwd)"
WORK_DIR="$DEMO_DIR/.work"
SEED="${E2E_SEED:-1}"
SCALE="${E2E_SCALE:-2000}"
GO_IMAGE="${GO_IMAGE:-golang:1.27.4-bookworm}"
export E2E_SEED="$SEED" E2E_SCALE="$SCALE" GO_IMAGE

compose() {
  docker compose --progress quiet -f "$DEMO_DIR/docker-compose.yml" "$@"
}

stack_down() {
  compose --profile tool --profile test down -v --remove-orphans >/dev/null 2>&1 || true
}

# in_target runs a command in the target container, which has wget and sits
# on the compose network.
in_target() {
  compose exec -T target "$@"
}

generate_fixture() {
  mkdir -p "$WORK_DIR/www"
  # The module and build caches are shared with the Makefile targets.
  docker volume create cardinalityd-gomod >/dev/null
  docker volume create cardinalityd-gocache >/dev/null
  docker run --rm -v "$REPO_DIR":/src -w /src \
    -v cardinalityd-gomod:/go/pkg/mod \
    -v cardinalityd-gocache:/root/.cache/go-build \
    -e GOFLAGS=-buildvcs=false "$GO_IMAGE" \
    go run ./tools/fixturegen -seed "$SEED" -scale "$SCALE" \
    -o demo/.work/www/metrics -truth demo/.work/truth.json
}

# expected_series reads the fixture's series count from the truth file
# without needing jq on the host.
expected_series() {
  tr -d ' \n' <"$WORK_DIR/truth.json" | sed -n 's/.*"series":\([0-9]*\)}$/\1/p'
}

wait_for() {
  local description="$1" attempts="$2"
  shift 2
  for _ in $(seq 1 "$attempts"); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "timed out waiting for: $description" >&2
  return 1
}

prometheus_has_fixture() {
  local want="$1" got
  got="$(in_target wget -q -O - 'http://prometheus:9090/api/v1/status/tsdb?limit=1' |
    sed -n 's/.*"numSeries":\([0-9]*\).*/\1/p')"
  [ -n "$got" ] && [ "$got" -ge "$want" ]
}

victoriametrics_has_fixture() {
  local want="$1" got
  got="$(in_target wget -q -O - 'http://victoriametrics:8428/api/v1/status/tsdb?topN=1' |
    sed -n 's/.*"totalSeries":\([0-9]*\).*/\1/p')"
  [ -n "$got" ] && [ "$got" -ge "$want" ]
}

stack_up() {
  stack_down
  generate_fixture
  local want
  want="$(expected_series)"
  if [ -z "$want" ]; then
    echo "could not read the series count from $WORK_DIR/truth.json" >&2
    return 1
  fi

  compose up -d --wait target prometheus victoriametrics

  # VictoriaMetrics gets the same exposition by import, so both backends
  # hold identical series.
  in_target wget -q -O /dev/null --post-file=/www/metrics \
    'http://victoriametrics:8428/api/v1/import/prometheus'
  in_target wget -q -O /dev/null 'http://victoriametrics:8428/internal/force_flush'

  wait_for "Prometheus to scrape $want series" 90 prometheus_has_fixture "$want"
  wait_for "VictoriaMetrics to index $want series" 90 victoriametrics_has_fixture "$want"
}
