# Security policy

## Supported versions

Fixes go into the latest release only. Upgrade to it before you report.

## Reporting a vulnerability

Report it privately through GitHub: **Security → Report a vulnerability**
on this repository (private vulnerability reporting), or email
**security@doneright.dev**. Do not open a public issue for it.

Say which version, command and source you used, what an attacker controls
(a metric name, a label value, a report or budget file, a backend's
response, a pull request), and what they gain. A reproduction helps most.
You will get an answer within a week; a fix and an advisory follow once the
problem is confirmed.

## What is in scope

cardinalityd reads untrusted input by design, and the documentation says
what it promises about it. A way around one of these promises is a
vulnerability:

- metric names, label names and values, reports and budget files are
  treated as untrusted: output cannot start a GitHub Actions workflow
  command or carry terminal control characters, and reading them is bounded
  in memory ([docs/BUDGET.md](docs/BUDGET.md#reading-reports));
- credentials are never printed and never forwarded to another host or
  scheme ([README.md](README.md#authentication-and-tls));
- calls to a backend stay within the documented, bounded set
  ([docs/API_CALLS.md](docs/API_CALLS.md));
- the setup action installs only an archive that matches the release's
  `checksums.txt`, and the actions never pass inputs into a script's text.

Not in scope: a gate that a pull request's own code defeats by writing the
reports or replacing the binary in its job, which the example workflows
say they do not prevent, and estimates that are wrong without anyone
attacking them (open an issue for those).
