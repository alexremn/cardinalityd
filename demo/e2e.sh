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
# the same from a container with nothing else in it. The exit code alone
# would also be zero for an empty report, so the output is checked too.
for backend in http://prometheus:9090 http://victoriametrics:8428; do
  out="$(compose --profile tool run --rm -T cardinalityd \
    top --source prom-api --target "$backend" --format json)"
  for want in '"schema_version": "1"' '"name": "fixture_uuid_requests_total"' '"warnings": []'; do
    if ! grep -qF "$want" <<<"$out"; then
      echo "binary run against $backend: output lacks $want" >&2
      exit 1
    fi
  done
done
compose --profile tool run --rm -T cardinalityd --version
echo "e2e: ok"
