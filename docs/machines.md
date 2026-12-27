---
title: Several machines
headline: Test disaster recovery on several machines
description: Run registered recovery plans on several machines over SSH, as one rehearsal with one report.
---

# Several machines

A **rehearsal** runs plans on several machines and evaluates them together: one recovery point, one recovery time and one result. Use it if the systems of an application are recovered in different places, need different operating systems, or are too large for one machine.

Each machine runs its own plan with its own `thawtest`, its own backups and its own approvals. The coordinating machine only starts the runs and collects their reports, over your existing SSH access. There is no agent, no server and no open port.

## Prepare the machines

On every machine, install the same version of Thawtest, write a [plan](plans.md), and register it. This is where backups, images and credentials are approved; nothing of this can be changed from the outside.

```sh
thawtest plans add -f shop-database.yaml --allow-source-root /backups --dedicated-host --trust-image postgres@sha256:…
thawtest plans run shop-database
```

`plans run` runs a registered plan once, with its stored approvals. It is refused if the plan or a plugin has changed since.

The coordinating machine needs `ssh` with a key that works without a password prompt, and the host keys in `known_hosts`. Unknown host keys are refused.

## Describe the rehearsal

[rehearsal.yaml](https://github.com/edgar4/thawtest/blob/main/examples/rehearsal.yaml) follows a [schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/rehearsal.schema.json):

```yaml
apiVersion: thawtest/v1alpha2
kind: RecoveryRehearsal
metadata: {name: shop}
spec:
  recoveryPoint: {age: 1h}
  members:
    - {id: database, machine: db-host, plan: shop-database}
    - {id: website, machine: web-host, plan: shop-website, dependsOn: [database]}
  objectives: {rto: 1h, rpo: 15m, skew: 5m}
  policies: {maxDuration: 2h}
```

| Field | Meaning |
|---|---|
| `members[]` | `id`; `machine`, a name; `plan`, the name under which it is registered there |
| `members[].sha256` | the digest that the plan must have, as `thawtest plan` prints it. Without it, the machine decides which version it runs. |
| `members[].dependsOn` | members that must have passed before this one starts |
| `recoveryPoint` | [the moment](point-in-time.md) for all members; replaces the one in their plans |
| `objectives` | for all members together, see below |
| `policies.maxDuration` | deadline for the whole rehearsal, at most 24h; cleanup has its own time after that |

Members run at the same time if they are on different machines and do not wait for each other. A machine runs one member at a time; names with the same host count as one machine, whatever their port. If a machine cannot be reached or the connection breaks, no other member is started there, because a run could still be active. If a member does not pass, those that depend on it are skipped and the others go on.

## Run it

Addresses are not part of the file. The operator gives them:

```sh
thawtest rehearse -f rehearsal.yaml \
  --machine db-host=ssh://recovery@10.0.0.7 \
  --machine web-host=ssh://recovery@10.0.0.8:2222
```

- `NAME=ssh://USER@HOST:PORT/STATE_FOLDER`; only the host is required. `NAME=local` is this machine.
- `--remote-program /opt/thawtest` if `thawtest` is not in the search path of a non-interactive SSH session.
- `--target-time TIME` replaces `recoveryPoint` for one run, `--dry-run` checks the file and shows the order without any connection.

The log of every member appears with its ID in front. The [exit code](results.md#exit-codes) follows the same rules as for a single run.

## The report

`thawtest report REHEARSAL_ID` prints the combined report as JSON ([schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/rehearsal-report.schema.json)) or, with `--format junit`, for CI systems. It contains the full report of every member. `thawtest history --rehearsals` lists earlier ones. Every machine also keeps the reports of its own runs.

| Value | How it is measured |
|---|---|
| recovery time | from the start of the rehearsal until the last member is verified, on the clock of the coordinating machine. It includes connecting, and the cleanup of members that others waited for. |
| backup age | from the oldest recovery point of any member to the recovery point that was asked for, or else to the start; 0 for a backup that was made later, while other members ran |
| skew | between the oldest and the newest recovery point of all members |

These need evidence from every member. If one is missing, they are unknown.

## When something breaks

| Event | What happens |
|---|---|
| A machine cannot be reached, or the connection breaks | The member ends with `MACHINE_UNAVAILABLE`, never as passed. |
| The connection breaks during a run | The machine notices that its input has ended, stops the run and cleans up. If the network fails without a sign, the run continues until SSH notices or its `maxDuration` ends it, and cleans up as well. |
| Ctrl-C, or the deadline | Every machine is asked to stop. The rehearsal waits for their cleanup and their reports. |
| The coordinating machine crashes | The stored report shows which runs were started where, and is never `passed`. |

After a broken connection, look at the run on the machine itself with `thawtest report RUN_ID` and, if necessary, `thawtest cleanup RUN_ID`.

## Security

- The coordinating machine can start registered plans and choose the recovery point. It cannot approve anything.
- A machine is trusted to tell the truth about its own run. Its report has to fit the request, but it is not signed.
- SSH runs with `BatchMode`, strict host key checking, and without agent, port or X11 forwarding.
- An SSH key usually allows any command. To limit it to rehearsals, set [only-rehearsals.sh](https://github.com/edgar4/thawtest/blob/main/examples/only-rehearsals.sh) as its forced command in `authorized_keys` on each machine:

```sh
restrict,command="/opt/backup/only-rehearsals.sh" ssh-ed25519 AAAA…
```

It accepts only what a rehearsal sends. If the state folder or the program is not the usual one, set them in the script and leave the folder out of the address.

## Limits

- The members cannot connect to each other: every run is [isolated](applications.md#isolation). To test systems together, restore them in one plan.
- The dashboard does not show rehearsals, and `daemon` does not schedule them. Use cron or a CI system for `thawtest rehearse`.
