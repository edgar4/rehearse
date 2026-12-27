---
title: Results and reports
headline: Restore test reports and exit codes
description: Outcomes, exit codes, error codes, report format, crash recovery and the state directory.
---

# Results and reports

Outcomes are fail-closed: only complete, positive evidence leads to `passed`. A passed run shows that this recovery point was restored on this host and that the listed checks passed. The report lists what was not covered in `limitations`.

## Exit codes

| Code | Outcome | Cause |
|---|---|---|
| 0 | `passed` | every required check and every objective passed, and cleanup completed |
| 1 | `failed` | a required check failed, or an integrity check of the backup failed |
| 2 | none | invalid plan or usage; no run was created |
| 3 | `error` | adapter error, timeout, exceeded quota, unavailable source, or incomplete cleanup |
| 4 | `failed` | all required checks passed, but the RTO, the RPO or the skew was missed |
| 5 | `error` | refused by policy, unsafe path, or missing capability |
| 6 | `inconclusive` | required evidence is unknown, for example the age of the backup |
| 130 | `cancelled` | interrupted by the operator |

If several apply, the precedence is 5, 3, 130, 1, 4, 6, 0. All causes are in the report, the most important first.

## Error codes

| Exit code | Codes |
|---|---|
| 1 | `ASSERTION_FAILED`, `INTEGRITY_MISMATCH` |
| 3 | `ADAPTER_ERROR`, `CLEANUP_INCOMPLETE`, `JOURNAL_ERROR`, `LIMIT_EXCEEDED`, `PLUGIN_PROTOCOL_ERROR`, `SOURCE_CHANGED`, `SOURCE_UNAVAILABLE`, `TIMEOUT`, and in [rehearsals](machines.md) `MACHINE_UNAVAILABLE` |
| 5 | `CAPABILITY_UNAVAILABLE`, `POLICY_DENIED`, `UNSAFE_PATH` |
| 4 | `OBJECTIVE_MISSED` |
| 6 | `EVIDENCE_UNKNOWN` |
| 130 | `CANCELLED` |

This is the mapping during a run. `CONFIG_INVALID`, `REFERENCE_INVALID` and `VERSION_UNSUPPORTED` are reported before a run exists, with exit code 2.

## Reports

```sh
thawtest history
thawtest report RUN_ID
thawtest report RUN_ID --format junit
```

The JSON report follows a published [schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/report.schema.json). It contains the digests of plan, policy and adapters, the recovery points, the result and duration of every task, RTO, RPO and skew with target and observed value, and the state of the cleanup. JUnit is a projection of it for CI systems. With `outputs: [junit]` in the plan, every run also writes it to `runs/RUN_ID/junit.xml` in the state directory and prints the path to stderr.

Messages are fixed strings. Restored content, secrets, host paths and entry names of archives are never included. The only exception is the checksum that `file.sha256` records with `recordActual: true`.

- `recoveryDurationMs` is measured from acceptance of the run until all steps and required checks have passed, on this host. It is no prediction for another one.
- `fetchDurationMs` of a recovery point is the time spent copying that backup, also if the copy failed. It is part of `recoveryDurationMs`, and missing if the copy never started or the run was interrupted.
- `recoveryTarget` is the moment that was asked for, and `parts` of a recovery point are the backups and logs that lead to it. Both exist only for [point-in-time recovery](point-in-time.md).
- A clock that moved backwards makes a duration unknown, not zero.

## Cancellation

The first SIGINT or SIGTERM cancels the running task and starts the cleanup, which has its own deadline (`cleanupTimeout`). A second SIGINT ends the process immediately and can leave resources behind.

## Crash recovery

Every run has a write-ahead journal. The intent to create a resource is synced to disk before the resource is created, so a crash cannot leave anything that is not recorded.

The next command that opens the state directory writes the missing report for an interrupted run, with exit code 3. It deletes nothing by itself:

```sh
thawtest cleanup RUN_ID --dry-run
thawtest cleanup RUN_ID
```

A resource is removed only if it carries the random ownership token of the run. Anything else with the same name is reported as unproven and kept.

## State directory

| System | Default |
|---|---|
| Linux | `$XDG_DATA_HOME/thawtest`, or `~/.local/share/thawtest` |
| macOS | `~/Library/Application Support/thawtest` |
| Windows | `%LocalAppData%\thawtest` |

`--state-dir` overrides it. The directory must be private to the user: mode 0700, or on Windows a DACL that admits only the user, SYSTEM and administrators. Thawtest creates it that way and refuses one that is open to others. Restored data is stored there only during a run; the plan, the journal and the report are kept. `thawtest prune --older-than-days 90` deletes the records of finished runs.
