package cli

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/alexremn/cardinalityd/internal/config"
)

const (
	redacted  = "REDACTED"
	schemeSep = "://"
)

// resolveTarget checks that the target suits the source, moves credentials
// embedded in a URL into h, and returns the target without them. Past this
// point no string that reaches a source, an error or the report carries a
// credential.
func (o *options) resolveTarget(h *config.HTTP) (string, error) {
	target := o.target
	if !strings.Contains(target, schemeSep) {
		return o.plainTarget(target)
	}
	if o.source == sourceOTLP {
		return "", usagef("--target %s: --source %s reads a file or - for stdin, not a URL",
			strconv.Quote(displayTarget(target)), sourceOTLP)
	}
	u, err := url.Parse(target)
	if err != nil {
		// The parser's own message quotes the URL, and even its cause can
		// quote part of a password, so neither is shown.
		return "", usagef("--target %s is not a valid URL; characters such as %% / ? # and @ in a password must be percent-encoded",
			strconv.Quote(displayTarget(target)))
	}
	// A password with an unescaped "/", "?" or "#" still parses: the part
	// before it becomes the host, and the rest, "@" included, lands in the
	// path, query or fragment. Sending that would put the password in a
	// request to the wrong host, so it is refused.
	if strings.Contains(u.EscapedPath(), "@") || strings.Contains(u.RawQuery, "@") || strings.Contains(u.EscapedFragment(), "@") {
		return "", usagef("--target %s has an \"@\" after the host; write it as %%40, or percent-encode the password it belongs to",
			strconv.Quote(displayTarget(target)))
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
// scrape or OTLP, and a mistake for the API.
func (o *options) plainTarget(target string) (string, error) {
	if o.source == sourcePromAPI {
		return "", usagef("--target %s must be an http:// or https:// URL", strconv.Quote(displayTarget(target)))
	}
	// user:password@host/metrics would otherwise be opened as a file, and
	// the failure would print the password as part of the path.
	if redact(target) != target {
		return "", usagef("--target %s looks like a URL with credentials but lacks http:// or https://; "+
			"read a file with such a name through stdin",
			strconv.Quote(displayTarget(target)))
	}
	return target, nil
}

// redact hides what may be user information in a target, whether or not it
// parses as a URL: everything between the scheme and the last "@". The last
// one anywhere, not the last one in the authority, because a mistyped
// password can contain the "/", "?" or "#" that would end the authority.
// Without a scheme it only does so when a ":" precedes the "@", so that a
// file name such as dump@2026.prom stays readable.
func redact(target string) string {
	start := 0
	hasScheme := false
	if i := strings.Index(target, schemeSep); i >= 0 {
		start = i + len(schemeSep)
		hasScheme = true
	}
	at := strings.LastIndexByte(target[start:], '@')
	if at < 0 {
		return target
	}
	if !hasScheme && !strings.Contains(target[start:start+at], ":") {
		return target
	}
	return target[:start] + redacted + target[start+at:]
}

// displayTarget is the target as it may appear in output: without user
// information and, for a URL, without a query string or fragment, which can
// carry tokens. It works on the text, so it holds for targets that do not
// parse.
func displayTarget(target string) string {
	if target == "-" {
		return "stdin"
	}
	shown := redact(target)
	if i := strings.Index(shown, schemeSep); i >= 0 {
		if end := strings.IndexAny(shown[i:], "?#"); end >= 0 {
			shown = shown[:i+end]
		}
	}
	return shown
}

// isURL reports whether a resolved target is fetched over HTTP.
func isURL(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}
