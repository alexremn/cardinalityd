package heuristics

import (
	"strings"
	"testing"
)

// classifyCase is one row: a value and the heuristic Classify must return.
type classifyCase struct {
	value string
	want  string
}

// classifyTable lists, per heuristic, values that must match it and values
// that must not (with what they are instead).
var classifyTable = map[string]struct {
	positives []string
	negatives []classifyCase
}{
	UUID: {
		positives: []string{
			"550e8400-e29b-41d4-a716-446655440000",
			"550E8400-E29B-41D4-A716-446655440000",
			"550e8400-E29B-41d4-A716-446655440000",
			"00000000-0000-0000-0000-000000000000",
			"ffffffff-ffff-ffff-ffff-ffffffffffff",
			"123e4567-e89b-12d3-a456-426614174000",
			"6ba7b810-9dad-11d1-80b4-00c04fd430c8",
			"f47ac10b-58cc-4372-a567-0e02b2c3d479",
			"01890a5d-ac96-774b-bcce-b302099a8057",
			"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
			"3F2504E0-4F89-11D3-9A0C-0305E82C3301",
			"deadbeef-dead-beef-dead-beefdeadbeef",
		},
		negatives: []classifyCase{
			{"550e8400e29b41d4a716446655440000", HexID},
			{"550e8400-e29b-41d4-a716-44665544000", ""},
			{"550e8400-e29b-41d4-a716-4466554400000", ""},
			{"{550e8400-e29b-41d4-a716-446655440000}", ""},
			{"550e8400-e29b-41d4-a716-446655440000x", ""},
			{"urn:uuid:550e8400-e29b-41d4-a716-446655440000", ""},
			{"g50e8400-e29b-41d4-a716-446655440000", ""},
			{" 550e8400-e29b-41d4-a716-446655440000", ""},
			{"550e8400-e29b-41d4-a716-446655440000\n", ""},
			{"550e8400_e29b_41d4_a716_446655440000", ""},
			{"550e8400-e29b-41d4-a716", ""},
			{"/users/550e8400-e29b-41d4-a716-446655440000", PathWithID},
		},
	},
	Timestamp: {
		positives: []string{
			"2024-01-02T03:04:05Z",
			"2024-01-02T03:04:05.123456789Z",
			"2024-01-02T03:04:05+02:00",
			"2024-01-02T03:04:05.5-07:00",
			"2024-01-02T03:04:05",
			"2024-01-02 03:04:05",
			"2024-01-02 03:04:05.123",
			"2024-01-02",
			"2024-02-29",
			"1700000000",
			"1262304000",
			"2051222400",
			"1700000000123",
			"1700000000123456",
			"1700000000123456789",
		},
		negatives: []classifyCase{
			{"1073741824", NumericID},
			{"2147483648", NumericID},
			{"1262303999", NumericID},
			{"2051222401", NumericID},
			{"999999999", NumericID},
			{"17000000001", NumericID},
			{"170000000012", NumericID},
			{"2051222400001", NumericID},
			{"20240102", NumericID},
			{"2023-02-29", ""},
			{"2024-13-01", ""},
			{"2024-01-02T25:00:00Z", ""},
			{"2024/01/02", ""},
			{"01/02/2024", ""},
			{"12:30:00", ""},
			{"-1700000000", ""},
			{"1.7e9", ""},
		},
	},
	IPAddress: {
		positives: []string{
			"10.0.0.1",
			"192.168.1.254",
			"1.2.3.4", // also what a four-part version string looks like
			"0.0.0.0",
			"255.255.255.255",
			"::1",
			"fe80::1",
			"fe80::1%eth0",
			"2001:db8::8a2e:370:7334",
			"2001:0db8:0000:0000:0000:ff00:0042:8329",
			"::ffff:10.0.0.1",
			"10.0.0.1:9100",
			"127.0.0.1:0",
			"[::1]:8080",
			"[2001:db8::1]:443",
		},
		negatives: []classifyCase{
			{"256.1.1.1", ""},
			{"1.2.3", ""},
			{"1.2.3.4.5", ""},
			{"01.2.3.4", ""},
			{"10.0.0.1:99999", ""},
			{"1.2.3.4:", ""},
			{"10.0.0.1 ", ""},
			{"v1.2.3.4", ""},
			{"1.2.3.4-rc1", ""},
			{"localhost:9100", ""},
			{"node-1:9100", ""},
			{"aa:bb:cc:dd:ee:ff", ""},
			{"10.0.0.0/8", ""},
			{"http://10.0.0.1/", ""},
		},
	},
	HexID: {
		positives: []string{
			"cafe1234",
			"deadbeef1",
			"a1b2c3d4",
			"1a2B3c4D",
			"ABCDEF12",
			"DEADBEEF00",
			"00000000f",
			"f0000000",
			"12345678a",
			"0123456789abcdef",
			"550e8400e29b41d4a716446655440000",
			"d3ecfd5e8c1a9f2b7c4e6a0b1d2f3e4c5a6b7c8d",
			"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		},
		negatives: []classifyCase{
			{"deadbeef", ""},
			{"cafebabe", ""},
			{"aaaaaaaaaaaaaaaa", ""},
			{"ffffff", ""},
			{"a1b2c3d", ""},
			{"abc123", ""},
			{"abcdefgh1", ""},
			{"0x1a2b3c4d", ""},
			{"a1b2 c3d4", ""},
			{"a1b2-c3d4e5", ""},
			{"12345678", NumericID},
			{"1234567890123456", NumericID},
			{"550e8400-e29b-41d4-a716-446655440000", UUID},
			{"/a1b2c3d4", PathWithID},
		},
	},
	NumericID: {
		positives: []string{
			"0",
			"7",
			"200",
			"404",
			"8231",
			"00042",
			"99999",
			"1073741824",
			"2147483648",
			"1262303999",
			"9999999999999999999",
			"18446744073709551615",
			"123456789012345678901234567890",
		},
		negatives: []classifyCase{
			{"-1", ""},
			{"+5", ""},
			{"3.14", ""},
			{"0.5", ""},
			{"1e6", ""},
			{"1,000", ""},
			{"1_000", ""},
			{"0x10", ""},
			{"12 ", ""},
			{"12a", ""},
			{"１２３", ""},
			{"٣", ""},
			{"1700000000", Timestamp},
		},
	},
	PathWithID: {
		positives: []string{
			"/api/users/42",
			"/api/users/123/orders",
			"/api/users/550e8400-e29b-41d4-a716-446655440000",
			"https://x.example/o/550e8400-e29b-41d4-a716-446655440000?x=1",
			"HTTPS://X.EXAMPLE/a/77",
			"http://host:8080/items/9001",
			"file:///var/lib/kubelet/pods/550e8400-e29b-41d4-a716-446655440000/volumes",
			"//cdn.example/img/1234",
			"/blobs/a1b2c3d4e5f6",
			"/repos/x/commits/d3ecfd5e8c1a9f2b7c4e6a0b1d2f3e4c5a6b7c8d",
			"/orders/00",
			"/v1/projects/12/keys",
			"/api/users/42?page=2",
			"/files/42#section",
		},
		negatives: []classifyCase{
			{"/api/v2/users", ""},
			{"/api/v10/users", ""},
			{"/api/users/7", ""},
			{"/", ""},
			{"/metrics", ""},
			{"/api/users/:id", ""},
			{"/api/users/{id}", ""},
			{"/static/main.3f2a1b9c.js", ""},
			{"/deadbeef", ""},
			{"/api/2fa", ""},
			{"/api/users?id=42", ""},
			{"/search#42", ""},
			{"https://x.example", ""},
			{"https://x.example/", ""},
			{"api/users/42", ""},
			{"ftp//x/42", ""},
			{"1http://x/42", ""},
		},
	},
	PodSuffix: {
		positives: []string{
			"web-7d4b9c6f5-x2k8p",
			"web-x2k8p",
			"api-https",
			"coredns-5d78c9869d-2xwzk",
			"ingress-nginx-controller-66b6c48dd5-jxk9p",
			"kube-proxy-x7v2k",
			"backup-28473621-bq5zt",
			"my.app-7c5ddbdf54-9zq4r",
			"web-bcdfgh-x2k8p",
			"web-bcdfghjklm-x2k8p",
			"0-x2k8p",
			"a-bcdfg",
			"job-22222",
		},
		negatives: []classifyCase{
			{"web-0", ""},
			{"nginx", ""},
			{"statefulset-12", ""},
			{"Web-7d4b9c6f5-x2k8p", ""},
			{"web-7d4b9c6f5-x2k8", ""},
			{"web-7d4b9c6f5-x2k8pq", ""},
			{"web-x2k8a", ""},
			{"web-x2k1p", ""},
			{"web-x2k0p", ""},
			{"-x2k8p", ""},
			{".web-x2k8p", ""},
			{"web_x2k8p", ""},
			{"web-7d4b9c6f5-x2k8p.svc", ""},
			{"web-x2k8p\n", ""},
		},
	},
}

func TestClassify_Table(t *testing.T) {
	for heuristic, tc := range classifyTable {
		if len(tc.positives) < 12 || len(tc.negatives) < 12 {
			t.Errorf("%s: want >= 12 positives and negatives, have %d and %d",
				heuristic, len(tc.positives), len(tc.negatives))
		}
		for _, v := range tc.positives {
			if got := Classify(v); got != heuristic {
				t.Errorf("Classify(%q) = %q, want %q", v, got, heuristic)
			}
		}
		for _, c := range tc.negatives {
			if c.want == heuristic {
				t.Fatalf("negative case %q for %s expects %s", c.value, heuristic, heuristic)
			}
			if got := Classify(c.value); got != c.want {
				t.Errorf("Classify(%q) = %q, want %q", c.value, got, c.want)
			}
		}
	}
}

func TestClassify_RejectsUnusableValues(t *testing.T) {
	cases := []classifyCase{
		{"", ""},
		{"\xff\xfe", ""},
		{"550e8400-e29b-41d4-a716-44665544000\xff", ""},
		{"/api/users/42\xc3", ""},
		{strings.Repeat("7", 1024), NumericID},
		{strings.Repeat("7", 1025), ""},
		{"/" + strings.Repeat("1", 1023), PathWithID},
		{"/" + strings.Repeat("1", 1024), ""},
	}
	for _, c := range cases {
		if got := Classify(c.value); got != c.want {
			t.Errorf("Classify(%.40q…) = %q, want %q", c.value, got, c.want)
		}
	}
}

func TestClassify_PodSuffixStrength(t *testing.T) {
	cases := []struct {
		value  string
		strong bool
	}{
		{"web-7d4b9c6f5-x2k8p", true},
		{"backup-28473621-bq5zt", true},
		{"web-bcdfgh-x2k8p", true},
		{"web-bcdfghjklm-x2k8p", true},
		{"web-x2k8p", false},
		{"api-https", false},
		{"web-bcdfg-x2k8p", false},        // 5-char middle part: too short for a hash
		{"web-bcdfghjklmn-x2k8p", false},  // 11-char middle part: too long for a hash
		{"backup-2847362-bq5zt", false},   // 7 digits: not a CronJob minute stamp
		{"backup-284736210-bq5zt", false}, // 9 digits, contains 0 and 1
	}
	for _, c := range cases {
		h, strong := classify(c.value)
		if h != PodSuffix || strong != c.strong {
			t.Errorf("classify(%q) = (%q, %v), want (%q, %v)", c.value, h, strong, PodSuffix, c.strong)
		}
	}
}

func TestIsIDLike(t *testing.T) {
	cases := map[string]bool{
		"id": true, "ID": true, "_id": true, "order_id": true, "ORDER_ID": true,
		"user_uid": true, "uid": true, "uuid": true, "trace_guid": true,
		"userId": true, "orderID": true, "podUid": true, "podUID": true,
		"code": false, "cpu": false, "port": false, "shard": false, "pid": false,
		"valid": false, "android": false, "squid": false, "VOID": false,
		"Valid": false, "ids": false, "id_type": false, "myUUID": false, "": false,
	}
	for name, want := range cases {
		if got := isIDLike(name); got != want {
			t.Errorf("isIDLike(%q) = %v, want %v", name, got, want)
		}
	}
}
