---
title: Application recovery
headline: Restore an application from a backup in Docker
description: Restore a database and files into isolated Docker containers, start the application on them, and check over HTTP and SQL that it works.
---

# Application recovery

With `docker.isolated`, Thawtest restores databases and files, starts the application next to them, and verifies it over HTTP and SQL, on a network without egress.

For a database alone, [`thawtest init`](start.md#a-database) writes the plan.

## Requirements

- Docker Engine 28 or later with Linux containers, on this machine. Engines behind `tcp://` or `ssh://` are refused. `thawtest doctor` reports whether it is usable.
- A **dedicated host**. Containers share its kernel and are no boundary against hostile images. Restore only workloads that you trust.
- All images pinned by digest. `thawtest run` offers to download missing ones when you start it at a terminal. Containers are created with `--pull never`, so a run itself never downloads anything.

## Run the example

```sh
git clone https://github.com/edgar4/thawtest && cd thawtest
go run ./examples/makefixture
thawtest run -f examples/application.yaml
```

It shows the three images and asks for your [approval](plans.md#approvals).

## Steps

[application.yaml](https://github.com/edgar4/thawtest/blob/main/examples/application.yaml) is a complete plan to start from. [dependencies.yaml](https://github.com/edgar4/thawtest/blob/main/examples/dependencies.yaml) has [several systems](#several-systems).

| Step | Details |
|---|---|
| `archive.extract` | unpacks the archive into the workspace |
| `postgres.restore` | Starts an empty server and loads the dump with `psql` or `pg_restore` in one transaction that stops at the first error. If the dump creates extensions, it goes into a database without those that the image may have put there. `custom` dumps are restored without owners and privileges. Roles that the dump names are created first, without the right to log in. |
| `postgres.recover` | Restores a physical backup to [an exact moment](point-in-time.md#postgresql). |
| `mysql.restore` | Starts an empty MySQL or MariaDB server and loads the dump of one database with the client in the image, which stops at the first error. MySQL cannot do this in one transaction. |
| `container.exec` | Runs `command` in a running service, without a shell. `source` or `file` is its standard input, and `output` a new file in the workspace for what it prints. Every other exit code than 0 is an error. |
| `container.start` | Starts the application. `files` is copied into a volume that is mounted read-only at `filesTarget`. `/tmp` is writable, with the size `scratchBytes`. |

Services reach each other by their `service` name. PostgreSQL uses `trust` authentication, and MySQL has the user `root` without a password, because only containers of this run can connect.

A dump that was cut off between two statements can load without an error. State its `sha256` in the [metadata](plans.md#recovery-point-metadata), and check what was restored.

### Database storage

`storageBytes` limits the data directory (default 256 MiB, MySQL 512 MiB).

| `storage` | Behaviour |
|---|---|
| `memory` (default) | A tmpfs. It also counts against `memoryBytes` of the environment. |
| `disk` | A labelled volume of the Docker engine, for databases that do not fit into memory. `storageBytes` counts against `maxBytes` of the plan. The size is measured every second with the program `du` of the image, as the user of the service, who must be able to read the folder; a service that exceeds it is stopped, and the run ends with `LIMIT_EXCEEDED`. It can write more until then. |

## Checks

- `http.status` and `http.json` send the request from the probe container, inside the network. No port is published on the host.
- `container.check` compares what a program in a service prints. Use it for systems without an adapter of their own, for example `redis-cli get key`. It can do anything that the container allows, so choose a command that only reads.
- `mysql.query` accepts one query and runs it as a user that has only `SELECT` and `SHOW VIEW`. In both kinds of query, a result without a row never passes, and tabs, line breaks and backslashes in a value appear as `\t`, `\n` and `\\`.
- `sql.query` accepts one query, with a semicolon only at its end; write `chr(59)` for one inside a string. It wraps the query in `COPY (…) TO STDOUT` and runs it as a role that has only `pg_read_all_data` and sees all rows despite row-level security, in a read-only transaction with a statement timeout.

## Several systems

An application often needs more than its database. For each system, decide how the plan treats it:

| System | In the plan |
|---|---|
| has its own backup | one source, and a step that restores it: `postgres.restore`, `mysql.restore`, `container.exec` for anything else, or a [plugin](plugins.md) |
| can start empty, such as a cache or a queue | `container.start` |
| belongs to somebody else, such as a payment service | a stand-in: `container.start` with `aliases`, so that the application finds it under the usual host name. The stand-in has to speak HTTPS itself if the application insists on it. |
| is not needed for the checks | leave it out |

Name the last two under `externalDependencies`. They are then listed as limitations in every report, so nobody mistakes the result for a test of the real system.

Use a [gate](plans.md#order-and-parallelism) to start the application only when its data is complete, and `consistencyGroup` in the [metadata](plans.md#recovery-point-metadata) to show that the backups belong to one moment. To restore all systems to the same moment, use [`recoveryPoint` and `skew`](point-in-time.md#several-systems).

## Isolation

The network is an internal bridge with `gateway_mode_ipv4=isolated`, so the host has no address in it. Before the first step, a probe container has to prove that:

1. the network is internal, isolated and without IPv6
2. the routing tables contain no default route and no gateway
3. a canary listener on the host is unreachable through every address of the host, `host.docker.internal` and the default bridge gateway

If any of this cannot be shown, the run ends with `CAPABILITY_UNAVAILABLE` (exit code 5) before the workload is started.

Every container runs with:

| Setting | Value |
|---|---|
| Privileges | `--cap-drop ALL`, `no-new-privileges`, private IPC and cgroup namespaces |
| File system | read-only root; declared volumes and `/tmp` are tmpfs with `noexec,nosuid,nodev` and a size limit; no bind mounts |
| Limits | `cpus` (1), `memoryBytes` (512 MiB, no swap) and `pids` (256), in the config of the environment |
| Network | no egress, DNS pointed at an unroutable address, proxy variables cleared |
| Logging | disabled, so no restored data reaches the logs of the engine |

Containers, volumes and the network are labelled with the run ID and a random ownership token. Teardown removes only what carries both, and only on the engine that the run was started on.

[Security](https://github.com/edgar4/thawtest/blob/main/SECURITY.md) describes the threat model and what it does not cover.
