---
title: Schedules and API
description: Cron schedules, the local dashboard and REST API, webhooks and Prometheus metrics.
---

# Schedules and API

An external scheduler such as cron or a CI pipeline works without any of this, because `thawtest run` reports its result as an [exit code](results.md#exit-codes). The built-in service adds schedules, a dashboard and an API.

```sh
thawtest plans add --allow-source-root /backups --schedule "30 3 * * *" --timezone Europe/Berlin
thawtest daemon --listen 127.0.0.1:7331
```

`plans add` stores the plan's path and digest together with the approvals. If the plan or a plugin changes, the plan is blocked until it is registered again. `thawtest plans run NAME` runs it once without the service.

`daemon` runs the scheduler in the foreground, and serves the dashboard and API only with `--listen`. `serve` does the opposite: dashboard and API, no scheduler. Use systemd, launchd or similar to keep the daemon running.

## Schedules

Five-field cron expressions (minute, hour, day of month, month, day of week) in an IANA time zone. Numbers, `*`, lists, ranges and steps are supported. If both day fields are restricted, a match of either is enough.

- **DST:** local times that do not exist are skipped; local times that occur twice fire once.
- **Overlap:** a run is skipped while the previous one of the same plan is active.
- **Missed runs:** there is no catch-up after downtime.

## Access

The service binds only to loopback and speaks plain HTTP. Use an SSH tunnel for remote access, with the same port on both sides, because the `Host` header is validated:

```sh
ssh -L 7331:127.0.0.1:7331 recovery-host
```

API clients send the token from the file `service-token` in the [state directory](results.md#state-directory) as `Authorization: Bearer TOKEN`. The dashboard exchanges it for a session cookie (`HttpOnly`, `SameSite=Strict`, 12 hours) and needs a CSRF token for every change. Cross-origin requests are rejected.

## API

All paths start with `/api/v1alpha1`, except `/healthz` and `/metrics`. Errors have a `code`, a `message` and a `requestId`.

| Request | Purpose |
|---|---|
| `GET /plans`, `GET /plans/{id}` | registered plans |
| `POST /plans/{id}/runs` | starts a run; an `Idempotency-Key` returns the same run until the service restarts |
| `GET /runs?plan=&outcome=&limit=&cursor=` | runs in reverse chronological order; `limit` is 50 by default and at most 200 |
| `GET /runs/{id}` | one run with its report and events |
| `GET /runs/{id}/events` | server-sent events; `Last-Event-ID` resumes the stream |
| `POST /runs/{id}/cancel` | cancels a run |
| `POST /runs/{id}/cleanup` | removes leftovers; the body repeats the ID: `{"confirm": "run-…"}` |
| `GET /adapters` | installed adapters |
| `GET /schedules`, `PUT /schedules/{id}` | schedules: `{"cron": "30 3 * * *", "timezone": "UTC", "enabled": true}` |
| `GET /healthz` | liveness, without authentication |

Plans cannot be registered through the API, because that would allow a web page to select files on the host.

## Webhooks

`--notify URL` posts a JSON object with `runId`, `plan`, `outcome`, `exitCode`, `cleanup`, `startedAt` and `finishedAt` for every run that did not pass. `--notify-always` includes passed runs. HTTPS is required except on loopback. Delivery is attempted three times.

With `--notify-secret FILE`, the header `X-Thawtest-Signature` contains `sha256=` and the hex HMAC-SHA256 of the body.

## Metrics

`--metrics` serves Prometheus metrics at `/metrics`, with the access token as bearer token.
