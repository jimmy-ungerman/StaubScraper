# AGENTS.md

Guidance for AI coding agents working in this repository. See [README.md](README.md) for configuration and endpoint reference.

## What this is

Staub Scraper logs in to the Staub & Son's fuel portal (`https://edstaub.myfuelportal.com`), scrapes propane tank readings, caches them in memory, and serves them as JSON over HTTP. It ships as a single static Go binary in a distroless Docker image.

## Layout

| Path | Purpose |
|---|---|
| `main.go` | Everything: portal client, HTML parsing, polling loop, HTTP handlers, `main` |
| `main_test.go`, `coverage_test.go` | Unit and handler tests (stdlib `testing`) |
| `testdata/tank.html` | Fixture of the portal tank page used by parser tests |
| `Dockerfile` | Multi-stage build; the image's `health` subcommand backs `HEALTHCHECK` |
| `.github/workflows/` | `ci.yml` (vet, test, image build, release preview), `release.yml` |
| `.releaserc.json` | semantic-release config driven by commit messages |

The only direct dependency is `github.com/PuerkitoBio/goquery`. Keep it that way unless there is a strong reason.

## Commands

```bash
go vet ./...          # must pass
go test -race ./...   # must pass; CI runs exactly this
go build -o staubscrape .
```

Run locally with `EMAIL`, `PASSWORD`, and `API_TOKEN` set (optional `PORT`, default `5123`).

Tests must never hit the real portal. Use `httptest` servers and `testdata/tank.html`.

## Conventions

- Idiomatic Go, `gofmt`-formatted. Prefer the standard library.
- Wrap errors with context (`fmt.Errorf("...: %w", err)`); do not swallow them.
- Add or update tests with every behavior change. Cover failure paths, not only the happy path.
- The `Dockerfile` copies only `main.go`; if you add source files, update the `COPY` line.
- Update `README.md` when configuration or endpoints change.

## Behavior that must be preserved

- **Health probes read the cache only.** `/health` and `/health/scrape` must never scrape the portal.
- **Serve the last good reading.** A failed scrape must not clear or replace cached data; `/tanks` keeps returning the last good reading and flags it `stale`.
- **Auth.** `/tanks` and `/health/scrape` require `Authorization: Bearer <API_TOKEN>`, compared in constant time. `/health` is unauthenticated.
- **Bounded input and timeouts.** HTTP server timeouts and the cap on parsed portal response size stay in place.
- **Graceful shutdown** on signal.
- Polling and retry cadence (every 2h; retries after 1, 5, 15 minutes) and the 2h15m staleness threshold are documented in the README; change them together.

## Security

- `EMAIL`, `PASSWORD`, and `API_TOKEN` come from the environment only. Never put them in source, logs, image `ENV`/`ARG`, workflow files, tests, or JSON responses.
- The portal base URL is fixed. Do not make it request-controlled, skip TLS verification, or forward credentials to other hosts on redirect.
- API routes are read-only JSON. Do not add routes that write, proxy, or return cookies, page HTML, or credential material.
- Keep GitHub workflow `permissions` minimal, and keep the container non-root.

## Commits and pull requests

Use [Conventional Commits](https://www.conventionalcommits.org/) for every commit and PR title: `type(optional-scope): subject`.

- Types: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`.
- Subject is imperative, lowercase, no trailing period, at most 72 characters.
- A body is optional; when present it explains why.

Releases are automated by semantic-release from these messages: `feat` bumps minor, `fix`/`perf`/`revert`/`build`/`chore(deps)` bump patch, and `!` or `BREAKING CHANGE` bumps major. Do not edit versions or tags by hand.
