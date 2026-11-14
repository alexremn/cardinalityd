package heuristics

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// maxValueLen bounds the work per value; longer values are not classified.
const maxValueLen = 1024

// Plausible Unix epoch window: 2010-01-01T00:00:00Z … 2035-01-01T00:00:00Z.
// ponytail: a fixed window keeps sizes such as 1073741824 and 2147483648 out;
// upgrade path: centre the window on the time of the scrape.
const (
	epochMin = 1262304000
	epochMax = 2051222400
)

var (
	uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

	// Kubernetes generates name suffixes from the alphabet of
	// k8s.io/apimachinery/pkg/util/rand: no vowels, no 0, 1 or 3.
	// Strong: Deployment → ReplicaSet → Pod, or CronJob → Job → Pod.
	podStrongRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*-(?:[bcdfghjklmnpqrstvwxz2456789]{6,10}|[0-9]{8})-[bcdfghjklmnpqrstvwxz2456789]{5}$`)
	// Weak: DaemonSet, Job or bare ReplicaSet pod; ordinary words fit too.
	podWeakRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*-[bcdfghjklmnpqrstvwxz2456789]{5}$`)

	idLikeRE = regexp.MustCompile(`(?i:(?:^|_)(?:id|uid|uuid|guid))$|[a-z](?:Id|ID|Uid|UID)$`)

	urlSchemeRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*$`)

	timeLayouts = [...]string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"}
)

// Classify returns the heuristic name a single value matches, or "".
func Classify(value string) string {
	h, _ := classify(value)
	return h
}

// classify is Classify that also reports whether a pod-suffix match is strong.
// The order matters: earlier, more specific shapes win.
func classify(v string) (heuristic string, strong bool) {
	if v == "" || len(v) > maxValueLen || !utf8.ValidString(v) {
		return "", false
	}
	switch {
	case uuidRE.MatchString(v):
		return UUID, false
	case isTimestamp(v):
		return Timestamp, false
	case isIP(v):
		return IPAddress, false
	case isHexID(v):
		return HexID, false
	case isDigits(v):
		return NumericID, false
	case isPathWithID(v):
		return PathWithID, false
	case podStrongRE.MatchString(v):
		return PodSuffix, true
	case podWeakRE.MatchString(v):
		return PodSuffix, false
	}
	return "", false
}

func isTimestamp(v string) bool {
	if isDigits(v) {
		return isEpoch(v)
	}
	for _, layout := range timeLayouts {
		if _, err := time.Parse(layout, v); err == nil {
			return true
		}
	}
	return false
}

// isEpoch reports whether an all-digit value is seconds, milliseconds,
// microseconds or nanoseconds inside the plausible window.
func isEpoch(digits string) bool {
	var scale uint64
	switch len(digits) {
	case 10:
		scale = 1
	case 13:
		scale = 1e3
	case 16:
		scale = 1e6
	case 19:
		scale = 1e9
	default:
		return false
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return false
	}
	return n >= epochMin*scale && n <= epochMax*scale
}

func isIP(v string) bool {
	if _, err := netip.ParseAddr(v); err == nil {
		return true
	}
	_, err := netip.ParseAddrPort(v)
	return err == nil
}

// isHexID requires both a digit and a letter so that words such as
// "deadbeef" and plain numbers do not count.
func isHexID(v string) bool {
	if len(v) < 8 {
		return false
	}
	var digit, letter bool
	for i := range len(v) {
		switch c := v[i]; {
		case '0' <= c && c <= '9':
			digit = true
		case 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
			letter = true
		default:
			return false
		}
	}
	return digit && letter
}

func isDigits(v string) bool {
	if v == "" {
		return false
	}
	for i := range len(v) {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func isPathWithID(v string) bool {
	path, ok := urlPath(v)
	if !ok {
		return false
	}
	for seg := range strings.SplitSeq(path, "/") {
		if uuidRE.MatchString(seg) || isHexID(seg) || (len(seg) >= 2 && isDigits(seg)) {
			return true
		}
	}
	return false
}

// urlPath returns the path of a path or scheme://host/… URL, without query
// or fragment.
func urlPath(v string) (string, bool) {
	if i := strings.IndexAny(v, "?#"); i >= 0 {
		v = v[:i]
	}
	if strings.HasPrefix(v, "/") {
		return v, true
	}
	scheme, rest, ok := strings.Cut(v, "://")
	if !ok || !urlSchemeRE.MatchString(scheme) {
		return "", false
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return "", false
	}
	return rest[i:], true
}

// isIDLike reports whether a label name says its values are identifiers.
func isIDLike(label string) bool {
	return idLikeRE.MatchString(label)
}
