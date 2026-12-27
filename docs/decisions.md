---
title: Design decisions
headline: Architecture decision records
description: The architecture decision records of Thawtest, with their status and consequences.
---

# Design decisions

## Requirements

These are non-negotiable. A change that breaks one is not accepted, and no decision below may contradict them.

| Principle | Requirement | Ensured by |
|---|---|---|
| Portability | No mandatory cloud provider, database or container runtime. | ADR 005, 006, 009, 016 |
| Extensibility | Anyone can implement an adapter in any programming language. | ADR 004, 007, 020 |
| Reproducibility | Recovery plans are version-controlled and executable. | ADR 003, 019, 021 |
| Safety | Recovery environments are isolated from production. | ADR 005, 006, 015, 029, 030 |
| Simplicity | One binary, minimal dependencies, straightforward configuration. | ADR 001, 003, 012, 017, 028 |
| Transparency | Every recovery stage produces measurable evidence. | ADR 008, 011, 014 |
| Independence | No mandatory accounts, licensing servers or external APIs. | ADR 002, 013 |
| Openness | Every feature is open source. | ADR 002 |

## Decision records

Architecture decision records (ADRs). Unless noted, they were accepted on 2026-12-26. They describe what is implemented, unless the status says otherwise. A decision is changed by a new, dated record that names the one it replaces, never by an implementation change alone.

| ADR | Decision | Reason | Consequence |
|---|---|---|---|
| 001 | Go modular monolith, one static binary per platform (`CGO_ENABLED=0`) | simpler to distribute than services | operating system differences stay behind small internal packages |
| 002 | Open source under Apache-2.0, without paid tiers or licence keys | reuse and contributions | no feature depends on a service of the project |
| 003 | Declarative plans in YAML or JSON with a strict JSON Schema | reviewable and deterministic; no scripting language | unknown fields are errors; schema and semantic checks must agree |
| 004 | Adapters declare capabilities; the engine has no branches for providers | new systems need no engine change | a plan whose required capabilities are missing is refused |
| 005 | The base environment restores inert data and executes nothing | useful offline, without containers | scope `data` proves nothing about an application |
| 006 | Docker is optional and the first environment for applications | widely available | trusted images on a dedicated host only; the kernel is shared |
| 007 | Plugins are separate programs that speak JSON-RPC 2.0, one message per line | any language and platform; no Go `plugin` package | strict framing, pinned digests and supervised processes |
| 008 | Write-ahead journal; an interrupted run is never resumed | a repeated restore step can have unknown effects | every effect is synced first; recovery only reports and cleans up |
| 009 | Files hold all state. See ADR 018 for the index | no database to install; evidence stays readable | locks are per run; the index can be rebuilt at any time |
| 010 | Replaced by ADR 021. Tasks run one at a time in the topological order of the DAG | deterministic results | `maxParallel` is accepted as an upper limit and has no effect |
| 011 | Fixed exit code precedence, and an explicit unknown state | CI can rely on the result | missing evidence is never reported as success |
| 012 | The dashboard is optional and embedded in the binary | no separate frontend to build or host | server-rendered HTML; same rules as the API |
| 013 | No network access and no telemetry by default | backups are sensitive | endpoints, credentials and webhooks need explicit approval |
| 014 | Backup times are claims of the source, not facts | file times change when a backup is copied | an unknown time makes an RPO inconclusive |
| 015 | No restore into production | a test must not be able to cause damage | plans have no field for a production target |
| 016 | The core supports Linux, macOS and Windows; adapters state their own [platforms](compatibility.md#platforms) | portability without weakening isolation to the lowest common level | what a platform cannot enforce is refused |
| 017 | Standard library where practical | less to audit | three direct dependencies: YAML, JSON Schema and `golang.org/x/sys` |
| 018 | The history index is a JSON file, not SQLite. Replaces the index part of the proposed ADR 009 | a list of runs needs no queries, and SQLite would be the largest dependency | reconsider if listing becomes slow with thousands of runs |
| 019 | Released formats are frozen. Older plans run unchanged under their own schema, and `migrate` edits the file instead of converting in memory. Accepted on 2026-12-27 | a digest identifies what was approved, and must not depend on the version of the program | the model has to be able to express every readable version |
| 020 | Plugins start containers only by asking the engine, over the same pipe (protocol 2). Extends ADR 004 and 007. Accepted on 2026-12-27 | an adapter for a database is of little use if it cannot start one, and a plugin with its own Docker access would bypass isolation, limits and cleanup | requests go both ways during an operation; only approved images from the plan can be started |
| 021 | Up to `maxParallel` tasks run at the same time, and required checks can be dependencies of steps. Replaces ADR 010. Accepted on 2026-12-27 | applications with several data stores take too long one after the other, and must not start on incomplete data | one goroutine schedules and alone writes the journal; the default stays 1, and `thawtest/v1alpha1` plans keep their old behaviour |
| 022 | Database storage on disk is measured, not enforced by a quota. Accepted on 2026-12-27 | Docker has no portable size limit for volumes, and a tmpfs does not hold real databases | a service can exceed its limit for about a second before it is stopped |
| 023 | A chain of backups is described by a catalog that the operator writes, and becomes one artifact, a tar file with an index. Accepted on 2026-12-27 | the engine and the format of a run stay the same, and any tool can produce the catalog | file times and names are never interpreted; what the catalog claims is shown as a claim |
| 024 | Several sources have a common RPO if the plan limits the time between their recovery points (`objectives.skew`). Extends ADR 014. Accepted on 2026-12-27 | few systems can prove a common snapshot, but the distance can always be measured | the spread is reported on its own and is no proof of consistency |
| 025 | Rehearsals on several machines start registered plans through the installed `ssh` and collect their reports. Accepted on 2026-12-27 | no agent, port, account or certificate of our own; approvals stay where the backups are | a member is one complete run, so members cannot connect to each other; a report from another machine is a statement of that machine |
| 026 | Scheduled runs that did not happen are recorded and reported, but not made up for. Notifications are stored until they are delivered. Accepted on 2026-12-27 | silence must not look like success | delivery is at least once, so receivers use `id`; only `thawtest status`, called from outside, notices that the daemon is gone |
| 027 | `init` chooses the image for a database dump from a list of official images in the program, pinned by digest. Accepted on 2026-12-27 | a plan needs a digest, and `init` must work without network access or a registry | every release has to update the list; dumps from newer servers are refused |
| 028 | From `thawtest/v1alpha3` on, a plan only has to state its sources, steps and checks. Everything else has a fixed default that is part of the version and of the digest. Extends ADR 003. Accepted on 2026-12-27 | half of a plan repeated the only allowed or the obvious value, which hid what matters | no default can weaken safety: production access, baseline capabilities and cleanup cannot be turned off. A default can only change with a new version |
| 029 | `scope` says what a passed run proves, not what it may start; that is `workload`. Without them, both follow from the adapters. Changes ADR 005 for `thawtest/v1alpha3`. Accepted on 2026-12-27 | restoring a database needs containers, but proves nothing about an application; such plans had to claim otherwise | a plan with the scope `data` can start containers, with the same isolation, approvals and capabilities as before |
| 030 | At a terminal, `run` and `plans add` ask for missing approvals and download missing images after a yes. Extends ADR 013. Accepted on 2026-12-27 | copying digests into flags is work without thought; a question that shows folders and images is easier to judge | exact names and digests are approved, as with flags, and nothing is remembered except by `plans add`. Without a terminal, only flags count. Credentials are never asked for |
| 031 | `init` reads which extensions a PostgreSQL dump creates, and also knows images for PostGIS and pgvector; `--image` names any other. Extends ADR 027. Accepted on 2026-12-27 | a restore without the extension fails with a message that does not name it | these images are maintained by the projects of the extensions, not by Docker; the PostGIS image exists only for amd64, and dumps with `postgis_tiger_geocoder` or `address_standardizer` need PostGIS 3.6, whose images are no longer updated |
| 032 | Before copying anything, a run compares the size of the backups with the free space on the disk of its workspace, and ends if they do not fit. On macOS it only warns. Accepted on 2026-12-27 | a copy that cannot fit wastes time and fills the disk of the machine | a run that could work must not be refused: `maxBytes` is not compared, because it is an upper limit and its default would refuse small backups on small machines, and macOS can delete caches and snapshots that count as used. The space that the restored data needs is not known before; a disk that fills up later still ends the run with an error |

## Name, licence and scope

- **Name:** Thawtest. The Go module path is `github.com/edgar4/thawtest`. Until 0.1.0-alpha.1 the name was Rehearse, which another backup testing tool already used. On 2026-12-27, a search in TMview, package registries and domains found no other use of the new name. It is not legal clearance, and no name was reserved.
- **Licence:** Apache-2.0 for code and documentation, see [LICENSE](https://github.com/edgar4/thawtest/blob/main/LICENSE).
- **In scope:** proving on an isolated host that a backup can be restored, and that data or an application passes stated checks. A rehearsal combines several such hosts.
- **Out of scope:** making backups, restoring into production, disaster failover, and confining hostile applications or plugins.

Accepted versions of formats are listed under [compatibility](compatibility.md). The threat model and its review are under [security review](security-review.md).
