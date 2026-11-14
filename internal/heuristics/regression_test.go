package heuristics

import (
	"fmt"
	"testing"
)

// idPaths returns n request paths that each contain a numeric ID.
func idPaths(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("/api/users/%d", 1000+i))
	}
	return out
}

func TestEvaluate_BoundedLabelsAreNotFlagged(t *testing.T) {
	cases := []struct {
		name string
		in   Input
	}{
		{"status codes", Input{Metric: "http_requests_total", Label: "code", Series: 6, Distinct: 6,
			Sample: []string{"200", "201", "204", "400", "404", "500"}}},
		{"cpu on 64 cores", Input{Metric: "node_cpu_seconds_total", Label: "cpu", Series: 512, Distinct: 64, Sample: numbers(0, 64, 1)}},
		{"cpu on 192 cores", Input{Metric: "node_cpu_seconds_total", Label: "cpu", Series: 1536, Distinct: 192, Sample: numbers(0, 192, 1)}},
		{"cpu on 448 cores", Input{Metric: "node_cpu_seconds_total", Label: "cpu", Series: 3584, Distinct: 448, Sample: numbers(0, 448, 1)}},
		{"ports", Input{Metric: "probe_success", Label: "port", Series: 3, Distinct: 3, Sample: []string{"80", "443", "9100"}}},
		{"histogram bounds", Input{Metric: "x_bucket", Label: "le", Series: 12, Distinct: 12, Sample: []string{"0.005", "0.5", "1", "+Inf"}}},
		{"200 Kafka partitions", Input{Metric: "kafka_topic_partition_current_offset", Label: "partition", Series: 200, Distinct: 200,
			Sample: numbers(0, 200, 1)}},
		{"dense partition_id", Input{Metric: "m", Label: "partition_id", Series: 200, Distinct: 200, Sample: numbers(0, 200, 1)}},
		{"dense shard_id", Input{Metric: "m", Label: "shard_id", Series: 12, Distinct: 12, Sample: numbers(0, 12, 1)}},
		{"dense worker_id", Input{Metric: "m", Label: "worker_id", Series: 32, Distinct: 32, Sample: numbers(0, 32, 1)}},
		{"dense gpu_id", Input{Metric: "m", Label: "gpu_id", Series: 8, Distinct: 8, Sample: numbers(0, 8, 1)}},
		{"one build revision", Input{Metric: "prometheus_build_info", Label: "revision", Series: 50, Distinct: 1, Sample: shas(1)}},
		{"two build revisions", Input{Metric: "prometheus_build_info", Label: "revision", Series: 50, Distinct: 2, Sample: shas(2)}},
		{"three build revisions", Input{Metric: "prometheus_build_info", Label: "revision", Series: 50, Distinct: 3, Sample: shas(3)}},
		{"cluster uuid as a dimension", Input{Metric: "http_requests_total", Label: "cluster_id", Series: 10000, Distinct: 3,
			Sample: []string{uuidA, uuidB, uuidC}}},
		{"region uuid as a dimension", Input{Metric: "http_requests_total", Label: "region_id", Series: 2000, Distinct: 4,
			Sample: uuids(4)}},
		{"sparse nameless numbers below the volume gate", Input{Metric: "m", Label: "value", Series: 999, Distinct: 999,
			Sample: numbers(48213, 256, 7919)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Evaluate(c.in, Options{}); got != nil {
				t.Errorf("Evaluate = %+v, want nil", got)
			}
		})
	}
}

func TestEvaluate_UnboundedLabelsAreFlagged(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		h    string
		want float64
	}{
		{"two request ids on an 11-bucket histogram", Input{Metric: "http_request_duration_seconds_bucket", Label: "request_id",
			Series: 22, Distinct: 2, Sample: uuids(2)}, UUID, 0.68},
		{"99 request ids on an 11-bucket histogram", Input{Metric: "http_request_duration_seconds_bucket", Label: "request_id",
			Series: 1089, Distinct: 99, Sample: uuids(99)}, UUID, 0.95},
		{"80 id paths on a 12-bucket histogram", Input{Metric: "http_request_duration_seconds_bucket", Label: "path",
			Series: 960, Distinct: 80, Sample: idPaths(80)}, PathWithID, 0.85},
		{"five request ids times other labels", Input{Metric: "http_requests_total", Label: "request_id",
			Series: 75, Distinct: 5, Sample: uuids(5)}, UUID, 0.75},
		{"request_id on every series", Input{Metric: "http_requests_total", Label: "request_id", Series: 1000, Distinct: 1000,
			Sample: uuids(256)}, UUID, 0.95},
		{"pods across a cluster", Input{Metric: "container_cpu_usage_seconds_total", Label: "pod", Series: 5000, Distinct: 500,
			Sample: podNames(256)}, PodSuffix, 0.9},
		{"pod uids on a big info metric", Input{Metric: "kube_pod_info", Label: "uid", Series: 5000, Distinct: 5000,
			Sample: uuids(256)}, UUID, 0.95},
		{"two sparse order ids", Input{Metric: "orders_total", Label: "order_id", Series: 2, Distinct: 2,
			Sample: []string{"48213", "77120"}}, NumericID, 0.53},
		{"dense user ids in volume", Input{Metric: "logins_total", Label: "user_id", Series: 5000, Distinct: 5000,
			Sample: numbers(1, 256, 19)}, NumericID, 0.66},
		{"sparse nameless numbers at the volume gate", Input{Metric: "m", Label: "value", Series: 1000, Distinct: 1000,
			Sample: numbers(48213, 256, 7919)}, NumericID, 0.51},
		{"sparse nameless numbers in volume", Input{Metric: "m", Label: "value", Series: 100000, Distinct: 100000,
			Sample: numbers(48213, 256, 7919)}, NumericID, 0.57},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertSingle(t, c.in, Options{}, c.h, c.want)
		})
	}
}

func TestEvaluate_IndexLikeNumbers(t *testing.T) {
	cases := []struct {
		name     string
		sample   []string
		distinct uint64
		want     float64
	}{
		{"below 16 with two values", []string{"15", "3"}, 2, 0},
		{"16 with two values", []string{"16", "3"}, 2, 0.53},
		{"below twice the distinct count", []string{"39", "0"}, 20, 0},
		{"at twice the distinct count", []string{"40", "0"}, 20, 0.69},
		{"too long for uint64", []string{"123456789012345678901234567890", "1"}, 2, 0.53},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := Input{Metric: "m", Label: "shard_id", Series: c.distinct, Distinct: c.distinct, Sample: c.sample}
			assertSingle(t, in, Options{}, NumericID, c.want)
		})
	}
}
