# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-12-26

Initial release of Ratatoskr, an HTTP server that turns contact form submissions
from static websites into emails over SMTP.

### Added

- HTTP API for submitting forms as JSON to `/v1/submit/<endpoint>`, with CORS
  for the allowed origins, and a health check at `/health`.
- JSON config file with any number of endpoints, each with its own token,
  allowed origins, recipients, members, and templates. The `-config`,
  `-http-address`, and `-log-level` flags select the file and override its
  values.
- Validation of the submitted members. The supported types are strings,
  booleans, integers, and lists of objects.
- Go templates for the subject and for the text and HTML versions of the emails.
  They are checked with sample submissions when the program starts.
- `ratatoskr check` command that validates the config and the templates without
  starting the server, for testing changes before a restart.
- `ratatoskr version` command that prints the version.
- Sending through any SMTP server with STARTTLS, implicit TLS, or no encryption.
  The password can be read from an environment variable.
- Reply-To address from a member of the submission.
- Protection against abuse with origin checks, endpoint tokens, honeypot
  members, body size limits, and rate limits for each client and endpoint.
- Support for trusted reverse proxies that send the client's address in
  `X-Real-IP`.
- Logs of requests and the outcomes of submissions, without the submitted
  values.
- Graceful shutdown that finishes the submissions in progress.
- Binaries for Linux on `amd64` and `arm64`.
- Example config, English and Finnish email templates, systemd unit, and nginx
  config.

[Unreleased]: https://github.com/anttikivi/ratatoskr/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/anttikivi/ratatoskr/releases/tag/v0.1.0
