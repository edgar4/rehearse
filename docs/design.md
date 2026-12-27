---
title: Architecture
headline: How isolated restore tests work
description: The execution model of Thawtest, from admission and the write-ahead journal to verification and teardown.
---

# Architecture

Thawtest is a single Go binary. The engine knows nothing about archives, databases or containers; those are adapters behind four interfaces: source, environment, step and check. Built-in adapters and [plugins](plugins.md) are used in the same way.

## Lifecycle of a run

| Phase | What happens |
|---|---|
| Resolve | The plan is parsed, validated against its schema, and bound to exact adapter versions. Steps and checks are sorted topologically. |
| Admit | The plan is checked against the approvals of the operator and the capabilities of the environment. A refusal here creates no run. |
| Accept | An immutable lock file records the canonical plan, the digests of plan, policy and adapters, and the capabilities. From now on, a report must follow. |
| Discover | Every source is resolved to one recovery point, not after the moment that the plan asks for, with ID, size, time and checksum. |
| Prepare | The environment is created with a random ownership token. |
| Fetch | The sources are copied into the workspace and compared with their recovery points. |
| Restore and verify | Steps and checks run as their dependencies and `maxParallel` allow. A step that does not pass ends the phase; a check only stops what depends on it. |
| Teardown | The environment is destroyed and then inspected again, also after a failure, a timeout or a cancellation. |
| Report | The evidence is evaluated and the report is written atomically. |

## Journal

The state directory holds a directory per run with `plan.lock.json`, the append-only journal `events.ndjson` and `report.json`. Every event is synced before the action that depends on it. If an event cannot be written, no further work starts.

An operating system lock marks a run as active. After a crash the lock is free, and the next command [reconciles](results.md#crash-recovery) the run from its journal.

## Workspace

All paths are resolved relative to an open directory handle (`os.Root`), so neither `..` nor a symlink that appears in between can lead out of the workspace. Files are created with `O_EXCL` and never overwritten. Byte and file quotas are accounted on every write, not measured afterwards.

## Trust boundaries

| Input | Treated as |
|---|---|
| Command line | trusted; the only way to grant access |
| Plan | untrusted; can request, but not approve |
| Backup content | hostile; size, type and name of every entry are checked |
| Restored application | trusted by the operator, and still confined to a [network without egress](applications.md#isolation) |
| Plugin | runs with the rights of the user; pinned by digest, but not confined |

The [threat model](https://github.com/edgar4/thawtest/blob/main/SECURITY.md) lists the protections and their limits.
