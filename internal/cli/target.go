package cli

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/config"
)

const redacted = "REDACTED"

// resolveTarget checks that the target suits the source, moves credentials
// embedded in a URL into h, and returns the target without them. Past this
// point no string that reaches a source, an error or the report carries a
// credential.
func (o *options) resolveTarget(h *config.HTTP) (string, error) {
	target := o.target
	if !strings.Contains(target, "://") {
		return o.plainTarget(target)
	}
	u, err := url.Parse(target)
	if err != nil {
		// The parser's own message quotes the URL, and even its cause can
		// quote part of a password, so neither is shown.
		return "", usagef("--target %s is not a valid URL; characters such as %% and @ in a password must be percent-encoded",
			strconv.Quote(redact(target)))
	}
	if u.User == nil {
		return target, nil
	}
	if h.BasicUser != "" {
		return "", usagef("credentials are given both in --target and with --basic-auth-user")
	}
	h.BasicUser = u.User.Username()
	h.BasicPassword, _ = u.User.Password()
	u.User = nil
	return u.String(), nil
}

// plainTarget handles a target without a scheme: a file or stdin for a
// scrape, and a mistake for the API.
func (o *options) plainTarget(target string) (string, error) {
	if o.source == sourcePromAPI {
		return "", usagef("--target %s must be an http:// or https:// URL", strconv.Quote(redact(target)))
	}
	// user:password@host/metrics would otherwise be opened as a file, and
	// the failure would print the password as part of the path.
	if redact(target) != target {
		return "", usagef("--target %s looks like a URL with credentials but lacks http:// or https://",
			strconv.Quote(redact(target)))
	}
	return target, nil
}

// redact hides the user information of anything shaped like a URL, whether
// or not it parses as one: the part of the authority before its last "@".
// Without a scheme it only does so when a ":" precedes the "@", so that a
// file name such as dump@2026.prom stays readable.
func redact(target string) string {
	start := 0
	hasScheme := false
	if i := strings.Index(target, "://"); i >= 0 {
		start = i + len("://")
		hasScheme = true
	}
	end := len(target)
	if i := strings.IndexAny(target[start:], "/?#"); i >= 0 {
		end = start + i
	}
	at := strings.LastIndexByte(target[start:end], '@')
	if at < 0 {
		return target
	}
	if !hasScheme && !strings.Contains(target[start:start+at], ":") {
		return target
	}
	return target[:start] + redacted + target[start+at:]
}

// displayTarget is the target as it may appear in output: without
// credentials and without a query string, which can carry tokens.
func displayTarget(target string) string {
	if target == "-" {
		return "stdin"
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return redact(target)
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// isURL reports whether a resolved target is fetched over HTTP.
func isURL(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}
