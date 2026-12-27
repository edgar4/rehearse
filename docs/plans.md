---
title: Plan reference
headline: Recovery plan reference
description: Every field of a Thawtest recovery plan in YAML, with its default. Sources, restore steps, checks, limits, RTO, RPO and approvals.
---

# Plan reference

A plan is a declarative YAML or JSON document that is validated against a [JSON Schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha3/recovery-plan.schema.json). `thawtest init` writes one for an archive or a database dump. Complete examples: [filesystem.yaml](https://github.com/edgar4/thawtest/blob/main/examples/filesystem.yaml), [application.yaml](https://github.com/edgar4/thawtest/blob/main/examples/application.yaml) and [dependencies.yaml](https://github.com/edgar4/thawtest/blob/main/examples/dependencies.yaml), which has several data stores. To run plans on several machines as one test, see [rehearsals](machines.md).

`thawtest validate` parses and resolves a plan. `thawtest plan` also prints its digest, the execution order, the limits and the [approvals](#approvals) that a run needs. Neither opens a source.

## Parsing

- YAML follows the 1.2 core schema: `no` is a string and `0777` is not octal.
- Unknown fields, duplicate keys, anchors, aliases, explicit tags and multiple documents are rejected.
- Relative paths are resolved against the directory of the plan file.
- Durations are an integer with the unit `ms`, `s`, `m`, `h` or `d`.
- After defaults are applied, the plan is canonicalized (RFC 8785) and hashed. The SHA-256 is `planSha256` in the report.

## Fields of `spec`

Only `sources`, `steps` and `checks` are required. Everything else has the default stated here. The defaults belong to the plan version, so they never change under a plan, and the digest covers them: stating a default does not change it.

| Field | Meaning |
|---|---|
| `scope` | What a passed run proves: `application` if a required check in the category `application`, such as `http.json`, uses the application; otherwise `data`. State `application` to have the plan refused if it has no such check. |
| `sources[]` | `id`, `adapter`, `config`. Resolved to immutable recovery points before anything is restored. |
| `environment` | `data.local` (private directory; default) or `docker.isolated` (containers on an internal bridge network) |
| `steps[]` | restore tasks; `dependsOn` names steps, or [checks as gates](#order-and-parallelism); `timeout` defaults to 10m |
| `checks[]` | assertions, run after all steps unless `dependsOn` says otherwise; `required: false` makes a check informational |
| `externalDependencies[]` | systems that the application needs and that the plan does not restore: `name`, and `step` if that step starts a stand-in. The report names them as limitations. |
| `objectives.rto` | upper bound for the time from acceptance of the run until all steps and required checks have passed |
| `recoveryPoint` | [the moment to restore to](point-in-time.md), as `time` or `age` |
| `objectives.rpo` | upper bound for the age of the oldest recovery point at acceptance, or for its distance from `recoveryPoint` |
| `objectives.skew` | upper bound for the time [between the recovery points](point-in-time.md#several-systems) of several sources |
| `policies` | limits and safety settings, see below |
| `cleanup.strategy` | `always`, the only value |
| `outputs` | `json` (default), `junit`. The JSON report is always written; `junit` adds a [JUnit file](results.md#reports). |

### Order and parallelism

Steps and checks form one directed acyclic graph.

- A check without `dependsOn` runs after all steps.
- A check with `dependsOn` can run earlier and be a **gate**: steps that depend on it start only if it passes. For example, do not start the application before a query has found the restored orders. If a gate fails, everything that depends on it is skipped, and the rest goes on.
- Only required checks can be gates.
- If a step fails, no further task starts. Tasks that are already running finish.
- Up to `policies.maxParallel` tasks run at the same time (default 1, at most 16). They share the limits of this machine, so an RTO that was measured with another value is not comparable.

Sources are discovered and copied one after the other, before the first step. In plans with `thawtest/v1alpha1`, checks cannot be gates and tasks run one at a time.

### Policies

| Field | Meaning |
|---|---|
| `workload` | `trusted-workload` allows programs to run in the environment, `data-only` forbids it. The default is what the adapters of the plan need. The scope `application` needs `trusted-workload`. |
| `productionAccess` | `deny`, the only value |
| `requiredCapabilities` | Further capabilities that the environment must provide. Those of `data.local`, and with `trusted-workload` those of `docker.isolated`, are always required. |
| `maxDuration` | deadline for the whole run; default 1h, at most 24h |
| `cleanupTimeout` | separate deadline for teardown; default 2m, at most 1h |
| `maxBytes` | default 20 GiB (21474836480); quota for fetched artifacts, restored files, their copies for containers, and the space reserved for database storage on disk together. It is enforced on every write; what a database really uses is measured every second, and the run fails if that is more than its `storageBytes`. The operator can refuse larger values with `--max-bytes`. |
| `maxParallel` | how many steps and checks may run at the same time; default 1, at most 16 |
| `maxFiles` | quota for files and directories; default 100,000, at most 1,000,000 |

| Environment | Capabilities |
|---|---|
| `data.local` | `workspace.containment`, `cleanup.ownership`, `limits.bytes`, `limits.files` |
| `docker.isolated` | the above, and `execution.scoped`, `network.egress-deny`, `limits.cpu`, `limits.memory` |

### Older versions

In `thawtest/v1alpha1` and `thawtest/v1alpha2`, `scope`, `environment`, `cleanup` and all policies except `cleanupTimeout` and `maxParallel` are required, and a plan with the scope `data` cannot start containers. [Migrate](compatibility.md#migrating-plans) a plan before you shorten it.

## Adapters

`thawtest adapters list` prints the installed adapters, including [plugins](plugins.md). The config schemas of the built-in ones are in [builtin-configs.json](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/builtin-configs.json).

| Kind | Adapter | Behaviour |
|---|---|---|
| source | `filesystem` | regular file below an approved root; symlinks in the plan's path are refused |
| | `s3` | one object, by key and optional `versionId` |
| | `filesystem.chain`, `s3.chain` | a full backup with the [incremental backups and logs](point-in-time.md) that lead to the recovery point |
| step | `archive.extract` | unpacks a `tar.gz`, or a chain of [incremental archives](point-in-time.md#files), into `destination`, which must not exist |
| | `postgres.restore` | restores a `custom`, `sql` or `sql.gz` dump in a single transaction |
| | `postgres.recover` | restores a physical backup and [replays the write-ahead log](point-in-time.md#postgresql) |
| | `mysql.restore` | restores a `sql` or `sql.gz` dump into MySQL or MariaDB |
| | `container.start` | starts an image and waits until `port` accepts connections, and `readyPath` answers |
| | `container.exec` | runs a program in a service, with a backup or a file as its input |
| check | `file.exists` | path exists with the type `regular` or `directory` |
| | `file.sha256` | digest of a file. With `recordActual: true`, a mismatch puts the actual digest into the report. Leave it off for sensitive files with few possible contents, because those can be guessed from a digest. |
| | `http.status` | status code of a GET; redirects are not followed |
| | `http.json` | value at a JSON Pointer (RFC 6901), compared in canonical form |
| | `sql.query` | result of a read-only query in PostgreSQL, compared as text |
| | `mysql.query` | the same for MySQL and MariaDB |
| | `container.check` | output of a program in a service, compared as text |

`archive.extract` accepts regular files and directories only. Symlinks, hard links, devices, sparse files, absolute paths, `..` segments, duplicate names, names that collide on a case-insensitive file system, and names that are not portable to Windows end the run with `UNSAFE_PATH`. Ownership and permission bits are not restored.

## Recovery point metadata

The RPO needs the time of the data. Thawtest does not derive it from file timestamps, because copying changes them. With `filesystem`, let the backup job write a sidecar file and name it in `config.metadata`:

```json
{"pointId": "2026-01-31", "recoveredAt": "2026-01-31T02:00:00Z", "sha256": "…"}
```

- `recoveredAt` (RFC 3339) is the snapshot time, not the upload time.
- `sha256` is optional. A mismatch is `INTEGRITY_MISMATCH`.
- Without `recoveredAt`, a plan with an `rpo` ends as `inconclusive`.
- `consistencyGroup` is an optional name that all backups of one coordinated snapshot share. With several sources, the RPO is only evaluated if all of them state the same one, or if the plan has `objectives.skew`.

A source that changes between discovery and fetch ends the run with `SOURCE_CHANGED`.

## S3 sources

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
thawtest run --allow-endpoint https://s3.eu-central-1.amazonaws.com --credential backup-reader=reader.json
```

- Requests are path-style and signed with AWS Signature Version 4. HTTPS is required except on loopback. Redirects are not followed and proxy variables are ignored.
- `reader.json` contains `accessKeyId`, `secretAccessKey` and optionally `sessionToken`. It must be readable only by you: mode 0600, or an equivalent DACL on Windows. Use a principal that has only `s3:GetObject` on this object, and `s3:GetObjectVersion` with `versionId`.
- `HEAD` pins the ETag and version ID; the `GET` sends them as `If-Match` and `versionId`.
- The recovery time comes from the user metadata `recovered-at` (RFC 3339), and the consistency group from `consistency-group`. The checksum comes from `config.sha256`, the user metadata `sha256` or a full-object SHA-256 checksum. Contradicting values are an error.
- Every approved credential can be used with every approved endpoint. Approve only the ones that this plan needs.
- There is no listing and no selection of the newest object. `s3.chain` selects backups [from a catalog](point-in-time.md#the-catalog).

## Approvals

The plan is untrusted input to the host policy. What it needs outside its own workspace has to be granted by you.

At a terminal, `thawtest run` and `thawtest plans add` show what is not granted yet and ask once. Images that are not on this machine are downloaded after you agree, and never otherwise. Without a terminal, nothing is asked and only flags count. `thawtest plan` lists the ones that a plan needs:

| Flag | Grants |
|---|---|
| `--allow-source-root DIR` | reading sources below this directory; if it is a link, the question shows its target, which is looked up again at every run |
| `--allow-endpoint URL` | connecting to this S3 endpoint |
| `--credential NAME=FILE` | never asked for: passing this secret to sources, and to steps of plugins that ask for it in the plan |
| `--dedicated-host` | starting containers; asserts that the host is set aside for recovery tests |
| `--max-bytes` | not an approval but a limit: a plan with a larger `maxBytes` is refused |
| `--trust-image IMAGE` | starting this image, by the exact digest in the plan |

A missing approval is `POLICY_DENIED` (exit code 5), before a run is created. The digest of the approvals is `policySha256` in the report.
