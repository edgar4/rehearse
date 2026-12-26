---
title: Application recovery
description: Restore PostgreSQL and files into isolated Docker containers and verify the running application.
---

# Application recovery

With `docker.isolated`, Rehearse restores a PostgreSQL dump, starts the application next to it, and verifies it over HTTP and SQL, on a network without egress.

## Requirements

- Docker Engine 28 or later with Linux containers, on this machine. Engines behind `tcp://` or `ssh://` are refused. `rehearse doctor` reports whether it is usable.
- A **dedicated host**. Containers share its kernel and are no boundary against hostile images. Restore only workloads that you trust.
- All images present locally and pinned by digest. Rehearse runs containers with `--pull never`.

## Run the example

```sh
git clone https://github.com/edgar4/rehearse && cd rehearse
go run ./examples/makefixture
sed -n 's/.*[iI]mage: \([^ ]*\).*/\1/p' examples/application.yaml | xargs -n 1 docker pull
```

Then approve the three images and run the plan:

```sh
rehearse run -f examples/application.yaml \
  --allow-source-root examples/fixtures --dedicated-host \
  $(sed -n 's/.*[iI]mage: \([^ ]*\).*/--trust-image \1/p' examples/application.yaml)
```

## Steps

[application.yaml](https://github.com/edgar4/rehearse/blob/main/examples/application.yaml) is a complete plan to start from.

| Step | Details |
|---|---|
| `archive.extract` | unpacks the archive into the workspace |
| `postgres.restore` | Starts an empty server and loads the dump with `psql` or `pg_restore` in one transaction that stops at the first error. `custom` dumps are restored without owners and privileges. |
| `container.start` | Starts the application. `files` is copied into a volume that is mounted read-only at `filesTarget`. `/tmp` is writable, with the size `scratchBytes`. |

Services reach each other by their `service` name. PostgreSQL uses `trust` authentication, because only containers of this run can connect. Its data directory is a tmpfs of `storageBytes` (default 256 MiB), which also counts against the memory limit of the container.

## Checks

- `http.status` and `http.json` send the request from the probe container, inside the network. No port is published on the host.
- `sql.query` accepts one query, with a semicolon only at its end; write `chr(59)` for one inside a string. It wraps the query in `COPY (…) TO STDOUT` and runs it as a role that has only `pg_read_all_data`, in a read-only transaction with a statement timeout.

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

[Security](https://github.com/edgar4/rehearse/blob/main/SECURITY.md) describes the threat model and what it does not cover.
