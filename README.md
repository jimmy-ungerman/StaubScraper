# Staub Scraper
A web scraper for your Staub & Son's propane tank.


## Configuration

| Variable | Required | Description |
|---|---|---|
| `EMAIL` | yes | Staub & Son's portal login email |
| `PASSWORD` | yes | Staub & Son's portal password |
| `API_TOKEN` | yes | Bearer token required by `/tanks` and `/health/scrape` |
| `PORT` | no | Listen port (default `5123`) |

## Endpoints

- `GET /tanks` — latest readings (`tanks`, `updated_at`, `stale`). Requires `Authorization: Bearer <API_TOKEN>`.
- `GET /health` — liveness; unauthenticated.
- `GET /health/scrape` — fails if the last scrape errored or the data is older than 2h15m. Requires the bearer token.

The portal is polled every 2 hours; failed scrapes are retried after 1, 5 and 15 minutes.
