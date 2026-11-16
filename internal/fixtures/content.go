package fixtures

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// dim is one label of a control metric and all of its values.
type dim struct {
	name   string
	values []string
}

// family is a control metric with one series per combination of its dims.
type family struct {
	name, typ, help string
	dims            []dim
}

// exploder is a metric whose label gets a fresh value on every series.
type exploder struct {
	name, typ, help, label, heuristic string
	value                             func(*rand.Rand) string
}

// mutation is a label Spec.Mutate adds to a control family.
type mutation struct {
	family, label, heuristic string
	value                    func(*rand.Rand) string
}

// Control label values are short, fixed and shaped like nothing an
// exploding label uses: no long digit runs, hex words, dates, dotted quads,
// generated suffixes or ID path segments.
var (
	methods  = []string{"GET", "POST", "PUT", "DELETE"}
	codes    = []string{"200", "201", "400", "404", "500"}
	handlers = []string{"/api/v1/orders", "/api/v1/products", "/api/v1/search", "/api/v1/users", "/healthz", "/metrics"}
	queues   = []string{"billing", "emails", "exports", "imports", "invoices", "notifications", "reports", "webhooks"}
	cpus     = []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15"}
	modes    = []string{"idle", "iowait", "system", "user"}
	// buckets use the canonical float form Prometheus normalises le to, so
	// the values an analyzer sees are the values in the file.
	buckets = []string{"0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1.0", "2.5", "5.0", "10.0", "+Inf"}
	envs    = []string{"prod", "staging", "dev"}
	podApps = []string{"checkout", "frontend", "payments", "search"}
)

const histogramFamily = "fixture_request_duration_seconds"

var crossFamilies = []family{
	{"fixture_http_requests_total", "counter", "HTTP requests by status code, route and method.",
		[]dim{{"code", codes}, {"handler", handlers}, {"method", methods}}},
	{"fixture_build_info", "gauge", "Build information.",
		[]dim{{"goversion", []string{"go1.26.7"}}, {"version", []string{"1.4.2"}}}},
	{"fixture_queue_depth", "gauge", "Jobs waiting per queue.",
		[]dim{{"queue", queues}}},
	{"fixture_cpu_seconds_total", "counter", "CPU time per core and mode.",
		[]dim{{"cpu", cpus}, {"mode", modes}}},
}

var exploders = []exploder{
	{"fixture_uuid_requests_total", "counter", "Requests by request ID.", "request_id", "uuid", uuidV4},
	{"fixture_hex_spans_total", "counter", "Spans by trace ID.", "trace_id", "hex-id", hexID},
	{"fixture_numeric_orders_total", "counter", "Orders by order ID.", "order_id", "numeric-id", numericID},
	{"fixture_timestamp_events_total", "counter", "Events by start time.", "started_at", "timestamp", timestamp},
	{"fixture_ip_connections", "gauge", "Open connections by client address.", "client_ip", "ip-address", ipv4},
	{"fixture_pod_restarts_total", "counter", "Container restarts by pod.", "pod", "pod-suffix", podName},
	{"fixture_path_requests_total", "counter", "Requests by raw request path.", "path", "path-with-id", pathWithID},
}

// mutations are ascending by family, then label. The smallest host, the
// queue depth, has 8 series: enough for every shape to score above the
// default minimum confidence, provided numeric IDs sit under a label name
// that says they are IDs (otherwise they need 1,000 distinct values).
var mutations = []mutation{
	{"fixture_cpu_seconds_total", "pod", "pod-suffix", podName},
	{"fixture_cpu_seconds_total", "trace_id", "hex-id", hexID},
	{"fixture_http_requests_total", "client_ip", "ip-address", ipv4},
	{"fixture_http_requests_total", "path", "path-with-id", pathWithID},
	{"fixture_http_requests_total", "request_id", "uuid", uuidV4},
	{"fixture_queue_depth", "enqueued_at", "timestamp", timestamp},
	{"fixture_queue_depth", "job_id", "numeric-id", numericID},
}

// uuidV4 returns a canonical lowercase version 4 UUID.
func uuidV4(r *rand.Rand) string {
	hi := r.Uint64()&^(0xf<<12) | 0x4<<12 // version nibble
	lo := r.Uint64()&^(0x3<<62) | 0x2<<62 // RFC 4122 variant bits
	s := fmt.Sprintf("%016x%016x", hi, lo)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// hexID returns 32 lowercase hex digits with at least one decimal digit and
// one letter, so it reads as neither a number nor a word.
func hexID(r *rand.Rand) string {
	for {
		s := fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())
		if strings.ContainsAny(s, "0123456789") && strings.ContainsAny(s, "abcdef") {
			return s
		}
	}
}

// numericID has at most 9 digits: Unix epoch seconds of plausible dates have
// 10, milliseconds and finer have more.
func numericID(r *rand.Rand) string { return digits(r, 5, 9) }

func pathWithID(r *rand.Rand) string { return "/api/users/" + digits(r, 5, 8) + "/orders" }

// digits returns a decimal number without leading zeros whose length is
// uniform in [minLen, maxLen].
func digits(r *rand.Rand, minLen, maxLen int) string {
	lo := int64(1)
	for range minLen - 1 + r.IntN(maxLen-minLen+1) {
		lo *= 10
	}
	return strconv.FormatInt(lo+r.Int64N(9*lo), 10)
}

// Timestamps fall in 2020-01-01 … 2029-12-29 UTC at second resolution.
const (
	timestampBase   = 1577836800 // 2020-01-01T00:00:00Z
	timestampWindow = 10 * 365 * 24 * 60 * 60
)

func timestamp(r *rand.Rand) string {
	return time.Unix(timestampBase+r.Int64N(timestampWindow), 0).UTC().Format(time.RFC3339)
}

func ipv4(r *rand.Rand) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], r.Uint32())
	return netip.AddrFrom4(b).String()
}

// podAlphabet is the alphabet Kubernetes draws generated name suffixes from.
const podAlphabet = "bcdfghjklmnpqrstvwxz2456789"

// podName mimics a Deployment pod: <app>-<ReplicaSet hash>-<pod suffix>.
func podName(r *rand.Rand) string {
	return podApps[r.IntN(len(podApps))] + "-" + podSuffix(r, 9) + "-" + podSuffix(r, 5)
}

func podSuffix(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = podAlphabet[r.IntN(len(podAlphabet))]
	}
	return string(b)
}
