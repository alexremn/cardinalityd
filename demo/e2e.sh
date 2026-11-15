#!/usr/bin/env bash
# End-to-end test: runs the Go tests in test/e2e against a real Prometheus,
# VictoriaMetrics, Thanos Query (over a sidecar on that Prometheus), Grafana
# Mimir and Cortex (fed by remote write from it), all holding a generated
# fixture, and against the OTLP file a real OpenTelemetry Collector wrote
# while scraping it.
#
# Usage: demo/e2e.sh        (or: make e2e)
#   E2E_SCALE=20000 demo/e2e.sh   series per exploding metric (default 2000)

# shellcheck source=demo/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# Remote write to Mimir and Cortex, and the external label the sidecar needs.
export PROMETHEUS_CONFIG=prometheus-e2e.yml

trap stack_down EXIT

# series_count <field> <wget args...> prints the first number in the answer
# that follows "<field>":.
series_count() {
  local field="$1"
  shift
  in_target wget -q -O - "$@" | grep -o "\"$field\":[0-9]*" | head -n 1 | cut -d: -f2 || true
}

# holds <want> <field> <wget args...> succeeds once the count reaches want.
holds() {
  local want="$1" got
  shift
  got="$(series_count "$@")"
  [ -n "$got" ] && [ "$got" -ge "$want" ]
}

# has_types <tenant> <base> succeeds once remote write has delivered the
# metadata, which it sends separately from the samples.
has_types() {
  in_target wget -q -O - --header "X-Scope-OrgID: $1" "$2/api/v1/metadata?metric=fixture_queue_depth" |
    grep -qF '"type":"gauge"'
}

# wait_for_backends waits until every backend holds all the series the demo
# Prometheus holds. Thanos Query answers 200 with zero series until it has
# found the sidecar, so a status code proves nothing.
wait_for_backends() {
  local want
  want="$(series_count numSeries 'http://prometheus:9090/api/v1/status/tsdb?limit=1')"
  wait_for "Thanos Query to see $want series" 120 \
    holds "$want" numSeries 'http://thanos-query:10902/api/v1/status/tsdb?limit=1'
  local tenant
  for tenant in cardinality-on cardinality-off; do
    wait_for "Mimir tenant $tenant to hold $want series" 120 \
      holds "$want" numSeries --header "X-Scope-OrgID: $tenant" 'http://mimir:9009/api/v1/user_stats'
    wait_for "Mimir tenant $tenant to hold the metadata" 120 has_types "$tenant" http://mimir:9009/prometheus
  done
  wait_for "Mimir's cardinality API to count $want active series" 120 \
    holds "$want" series_count_total --header 'X-Scope-OrgID: cardinality-on' \
    'http://mimir:9009/prometheus/api/v1/cardinality/label_values?label_names[]=__name__&limit=1&count_method=active'
  wait_for "Cortex to hold $want series" 120 \
    holds "$want" numSeries --header 'X-Scope-OrgID: e2e' 'http://cortex:9009/api/v1/user_stats'
  wait_for "Cortex to hold the metadata" 120 has_types e2e http://cortex:9009/prometheus
}

started=$SECONDS
stack_up mimir cortex thanos-sidecar thanos-query thanos-query-empty
wait_for_backends
echo "e2e: backends ready after $((SECONDS - started))s"
compose --profile test run --rm e2e

# The tests run the commands in-process; this proves the built binary does
# the same from a container with nothing else in it. The exit code alone
# would also be zero for an empty report, so the output is checked too.
for backend in http://prometheus:9090 http://victoriametrics:8428 http://thanos-query:10902; do
  out="$(compose --profile tool run --rm -T cardinalityd \
    top --source prom-api --target "$backend" --format json)"
  for want in '"schema_version": "1"' '"name": "fixture_uuid_requests_total"' '"warnings": []'; do
    if ! grep -qF "$want" <<<"$out"; then
      echo "binary run against $backend: output lacks $want" >&2
      exit 1
    fi
  done
done
out="$(compose --profile tool run --rm -T cardinalityd \
  top --source otlp --target /otlp/metrics.jsonl --format json)"
for want in '"type": "otlp"' '"name": "fixture_uuid_requests_total"' '"warnings": []'; do
  if ! grep -qF "$want" <<<"$out"; then
    echo "binary run against the Collector's file: output lacks $want" >&2
    exit 1
  fi
done
# A backend that cannot be reached is an error about reaching it, with exit
# code 1, also when metrics are named.
set +e
out="$(compose --profile tool run --rm -T cardinalityd \
  top --source prom-api --target http://no-such-host.invalid:9090 --metric up 2>&1)"
code=$?
set -e
if [ "$code" -ne 1 ] || ! grep -qF 'cannot reach the backend: ' <<<"$out"; then
  echo "binary run against an unreachable backend: exit $code, output: $out" >&2
  exit 1
fi
compose --profile tool run --rm -T cardinalityd --version
echo "e2e: ok after $((SECONDS - started))s"
