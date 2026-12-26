# Guide

## How a run works

1. Rehearse reads the plan and refuses it if anything is unknown, missing or not approved.
2. It looks up the backup and fixes its identity, so that it cannot change unnoticed.
3. It creates an empty, private environment and copies the backup into it.
4. It runs the steps in order, then the checks.
5. It deletes the environment, whatever happened before.
6. It writes the report.

`rehearse validate` does only the first part, and `rehearse plan` shows the order of the steps and what the plan needs. Neither opens a backup.

## Writing a plan

`rehearse init` writes a commented plan to `rehearse.yaml`. [examples/filesystem.yaml](../examples/filesystem.yaml) and [examples/application.yaml](../examples/application.yaml) are complete examples, and the [schema](../schemas/v1alpha1/recovery-plan.schema.json) can be used in an editor.

| Part | Meaning |
|---|---|
| `scope` | `data` or `application`: what the plan is able to show |
| `sources` | the backups to read |
| `environment` | `data.local` (a temporary folder) or `docker.isolated` (containers without a network route out) |
| `steps` | how to restore; `dependsOn` sets the order |
| `checks` | what must be true afterwards; `required: false` makes a check informative |
| `objectives` | `rto`: the longest acceptable recovery time; `rpo`: the greatest acceptable age of the backup |
| `policies` | limits for time, bytes and files, and the protections that must be available |

Relative paths start at the folder of the plan file. Unknown fields, repeated keys and YAML features such as anchors are errors.

### Adapters

`rehearse adapters list` shows what is installed. The settings of each built-in adapter are in [builtin-configs.json](../schemas/v1alpha1/builtin-configs.json).

| Kind | Adapters |
|---|---|
| source | `filesystem`, `s3` |
| environment | `data.local`, `docker.isolated` |
| step | `archive.extract` (tar.gz), `postgres.restore`, `container.start` |
| check | `file.exists`, `file.sha256`, `http.status`, `http.json`, `sql.query` |

### The age of a backup

Rehearse does not guess the age from file dates, because copying changes them. Let your backup job write a small file next to the backup and name it as `metadata`:

```json
{"pointId": "2026-01-31", "recoveredAt": "2026-01-31T02:00:00Z", "sha256": "…"}
```

`recoveredAt` is the time of the data, not of the upload. `sha256` is optional and is checked. Without a time, a plan with an `rpo` ends as `inconclusive`.

## Running a plan

```sh
rehearse run --allow-source-root /backups
```

Everything outside the plan's own folder and environment needs approval on the command line, so that a changed plan cannot help itself:

| Flag | Approves |
|---|---|
| `--allow-source-root FOLDER` | reading backups below this folder |
| `--allow-endpoint URL` | contacting this S3 server |
| `--credential NAME=FILE` | giving this secret to sources |
| `--dedicated-host` | starting containers; confirms that this machine is set aside for recovery tests |
| `--trust-image IMAGE` | starting this exact image |

Press Ctrl-C once to stop a run. It cleans up first. A second time ends the program at once.

### Results

| Exit code | Result |
|---|---|
| 0 | passed: every required check and every objective passed, and cleanup was complete |
| 1 | failed: a required check was not met |
| 2 | the plan or the command is not valid; nothing was started |
| 3 | error: the recovery could not be completed, for example because of a time limit |
| 4 | failed: all checks passed, but an objective was missed |
| 5 | refused for safety, or cleanup was incomplete |
| 6 | inconclusive: something that was asked for could not be determined |
| 130 | cancelled |

`rehearse report RUN_ID` prints the report as JSON, and `--format junit` prints it for CI systems. `rehearse history` lists earlier runs.

### After a crash

If the program or the machine stops during a run, the next command records the run as an error. It deletes nothing by itself. `rehearse cleanup RUN_ID --dry-run` shows what was left behind, and the same command without `--dry-run` removes it.

### Where records are kept

Records are in `rehearse` in the user data folder: `~/.local/share` on Linux, `~/Library/Application Support` on macOS and `%LocalAppData%` on Windows. Use `--state-dir` for another place. Restored data is kept there only during a run. `rehearse prune --older-than-days 90` deletes old records.

## Restoring an application

The `docker.isolated` environment needs a local Docker engine. `rehearse doctor` tells whether it is usable. Pull the images first and name them by digest; Rehearse never downloads images.

```sh
rehearse run -f examples/application.yaml \
  --allow-source-root examples/fixtures --dedicated-host \
  --trust-image busybox@sha256:… --trust-image postgres@sha256:… --trust-image python@sha256:…
```

Use the digests from the plan. Before anything else starts, a small probe container has to show that it can reach neither other machines nor this one. If that cannot be shown, the run is refused.

Containers have a read-only file system, no added rights, limited processor, memory and processes, and keep the database in memory. Checks reach the application from inside its network.

## Backups in S3

```yaml
sources:
  - id: files
    adapter: s3
    config:
      endpoint: https://s3.eu-central-1.amazonaws.com
      region: eu-central-1
      bucket: my-backups
      key: daily/backup.tar.gz
      credential: backup-reader
```

```sh
rehearse run --allow-endpoint https://s3.eu-central-1.amazonaws.com --credential backup-reader=reader.json
```

`reader.json` contains `accessKeyId` and `secretAccessKey`, and optionally `sessionToken`. Only you may be able to read the file. Use a key that can only read this backup.

Store the time of the data as object metadata `recovered-at` (RFC 3339) and the checksum as `sha256`. Rehearse reads one named object, optionally one `versionId`; it does not search for the newest one.

## Schedules and the dashboard

A plan has to be registered with its approvals before it can run without you:

```sh
rehearse plans add --allow-source-root /backups --schedule "30 3 * * *" --timezone Europe/Berlin
rehearse daemon --listen 127.0.0.1:7331
```

If the plan file or a plugin changes, the plan stops running until you register it again.

`rehearse daemon` runs schedules while it is running. It does not install itself as a service, and without `--listen` it opens no port. `rehearse serve` shows the dashboard without running schedules. The access token is in `service-token` in the state folder.

A schedule has five fields: minute, hour, day of the month, month and day of the week. Numbers, `*`, lists, ranges and steps are allowed. If both days are given, either one is enough.

- When clocks go forward, a time that does not exist is skipped.
- When clocks go back, a time that occurs twice runs once.
- If the previous run of the plan is still active, the new one is skipped.
- Times that pass while the daemon is not running are not made up for.

The service listens only on this machine, without encryption. To use it from elsewhere, use an SSH tunnel and open the same address:

```sh
ssh -L 7331:127.0.0.1:7331 recovery-host
```

### Notifications and metrics

`--notify URL` posts the plan name, run ID, result and times of runs that did not pass; `--notify-always` includes the others. With `--notify-secret FILE`, the header `X-Rehearse-Signature` contains `sha256=` and the HMAC-SHA256 of the body.

`--metrics` serves Prometheus metrics at `/metrics`, with the access token as bearer token.

### API

All paths start with `/api/v1alpha1` and need `Authorization: Bearer TOKEN`. Errors have a `code`, a `message` and a `requestId`.

| Request | Purpose |
|---|---|
| `GET /plans`, `GET /plans/{id}` | registered plans |
| `POST /plans/{id}/runs` | start a run; repeating an `Idempotency-Key` returns the same run until the service restarts |
| `GET /runs?plan=&outcome=&limit=&cursor=` | runs, the newest first |
| `GET /runs/{id}` | one run with its report and events |
| `GET /runs/{id}/events` | events as they happen; `Last-Event-ID` resumes |
| `POST /runs/{id}/cancel` | stop a run |
| `POST /runs/{id}/cleanup` | remove leftovers; the body repeats the ID: `{"confirm": "run-…"}` |
| `GET /adapters` | installed adapters |
| `GET /schedules`, `PUT /schedules/{id}` | schedules: `{"cron": "30 3 * * *", "timezone": "UTC", "enabled": true}` |
| `GET /healthz` | whether the service answers; needs no token |

Plans cannot be registered through the API, because that would let a web page choose files.
