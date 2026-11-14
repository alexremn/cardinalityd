#!/usr/bin/env bash
# Demo: analyse a generated fixture four ways — by scraping it, through a
# real Prometheus, through a real VictoriaMetrics, and from the OTLP file a
# real OpenTelemetry Collector wrote while scraping it.
#
# Usage: demo/demo.sh        (or: make demo)
#   KEEP=1 demo/demo.sh      leave the stack running; stop it with: make demo-down
#   E2E_SCALE=20000 demo/demo.sh   series per exploding metric (default 2000)

# shellcheck source=demo/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

if [ ! -x "$REPO_DIR/bin/cardinalityd-linux" ]; then
  echo "bin/cardinalityd-linux is missing: run 'make demo' or 'make build-linux' first" >&2
  exit 1
fi

cleanup() {
  if [ "${KEEP:-}" = "1" ]; then
    echo
    echo "The stack is still running. Stop it with: make demo-down"
    return
  fi
  stack_down
}
trap cleanup EXIT

# step prints a command the way a user would type it, then runs it.
step() {
  echo
  echo "────────────────────────────────────────────────────────────────────────"
  echo "\$ cardinalityd $*"
  echo
  compose --profile tool run --rm -T cardinalityd "$@"
}

echo "Starting Prometheus, VictoriaMetrics, an OpenTelemetry Collector and a fixture target (scale $SCALE)…"
stack_up

step top --source scrape --target http://target:8080/metrics --limit 8
step top --source prom-api --target http://prometheus:9090 --limit 8 \
  --pricing grafana-cloud --teams /etc/cardinalityd/teams.yaml
step analyze --source prom-api --target http://victoriametrics:8428 --limit 3
step fix fixture_path_requests_total --source prom-api --target http://prometheus:9090
step top --source otlp --target /otlp/metrics.jsonl --limit 8
