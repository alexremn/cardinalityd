#!/usr/bin/env bash
# End-to-end test: runs the Go tests in test/e2e against a real Prometheus
# and a real VictoriaMetrics holding a generated fixture.
#
# Usage: demo/e2e.sh        (or: make e2e)
#   E2E_SCALE=20000 demo/e2e.sh   series per exploding metric (default 2000)

# shellcheck source=demo/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap stack_down EXIT

stack_up
compose --profile test run --rm e2e

# The tests run the commands in-process; this proves the built binary does
# the same from a container with nothing else in it.
for backend in http://prometheus:9090 http://victoriametrics:8428; do
  compose --profile tool run --rm -T cardinalityd \
    top --source prom-api --target "$backend" --format json >/dev/null
done
compose --profile tool run --rm -T cardinalityd --version
echo "e2e: ok"
