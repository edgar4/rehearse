---
title: Point-in-time recovery
headline: Test point-in-time recovery
description: Restore incremental backups and transaction logs to an exact moment, and keep several systems at the same moment.
---

# Point-in-time recovery

A plan can name the moment to which it restores. Each source then delivers its newest backup from before that moment, with the incremental backups and transaction logs that lead to it.

```yaml
spec:
  recoveryPoint:
    age: 1h                       # or time: 2026-01-31T09:30:00Z
  sources:
    - id: database
      adapter: filesystem.chain
      config:
        catalog: /backups/db/catalog.json
  steps:
    - id: recover
      adapter: postgres.recover
      config:
        image: postgres@sha256:…  # the major version of the backup
        service: db
        source: database
        storage: disk
        storageBytes: 21474836480
  objectives:
    rpo: 5m                       # at most this much lost before the moment
```

- `age` counts back from the start of the run, `time` is fixed (RFC 3339). `thawtest run --target-time TIME` replaces both for one run.
- Without `recoveryPoint`, every source delivers its newest state.
- With `recoveryPoint`, the RPO is the time between that moment and the oldest recovery point, not the age of the backup.
- A source with a single backup, such as `filesystem` or `s3`, works too. The run ends with `SOURCE_UNAVAILABLE` if its backup is newer than the recovery point, and with `EVIDENCE_UNKNOWN` if its metadata does not state a time. A plan without a setting for the metadata is refused.
- The report has the requested moment as `recoveryTarget`, and every backup and log that was applied under `recoveryPoints[].parts`, with checksums.

## The catalog

`filesystem.chain` and `s3.chain` read a JSON file that lists the backups. It follows a [schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/backup-catalog.schema.json):

```json
{"version": "1", "backups": [
  {"id": "sunday", "type": "full", "firstLog": "0A", "path": "sunday.tar.gz", "recoveredAt": "2026-01-25T02:10:00Z", "sizeBytes": 73400320, "sha256": "…"},
  {"id": "monday", "type": "incremental", "parent": "sunday", "firstLog": "0C", "path": "monday.tar.gz", "recoveredAt": "2026-01-26T02:01:00Z", "sizeBytes": 1048576, "sha256": "…"},
  {"id": "0C", "type": "log", "parent": "0B", "path": "wal/0C.gz", "recoveredAt": "2026-01-26T02:15:00Z", "sizeBytes": 65536, "sha256": "…"}
]}
```

| Field | Meaning |
|---|---|
| `parent` | for an `incremental` backup, the one that it builds on; for a `log`, the log directly before it |
| `firstLog` | the first log that has to be replayed after this backup |
| `path` | relative to the catalog, with forward slashes |
| `recoveredAt` | Every change until then is in this backup, or in this log and those before it. State an earlier time if you are not sure, never a later one. |
| `consistencyGroup` | as in the [metadata of a single backup](plans.md#recovery-point-metadata); counts only if no log is replayed |

The newest full or incremental backup that is not after the recovery point is selected, then its parents, then the logs from `firstLog` on until one covers the recovery point. If the logs end earlier, the recovery point of the source is the end of the last one, and the RPO shows the difference. A chain can have at most 4096 parts.

`s3.chain` has the settings `endpoint`, `region`, `bucket`, `credential` and `catalog`, which is the key of the JSON object. Its credential needs `s3:GetObject` for everything below the folder of the catalog. Otherwise the rules for [S3 sources](plans.md#s3-sources) apply. Checksum and size in the catalog pin the content.

## PostgreSQL

`postgres.recover` unpacks the full backup into an empty container, applies incremental ones with `pg_combinebackup`, replays the write-ahead log up to the recovery point, and promotes the server.

| Requirement | Details |
|---|---|
| Backups | a `tar` or `tar.gz` of the folder that `pg_basebackup` writes, including `backup_label` and `backup_manifest` |
| Logs | segment files under their original names, plain or as `.gz`; `.history` files of timelines too |
| Version | PostgreSQL 14 or later; 17 or later for incremental backups. The image must have the same major version, and the same C library if indexes depend on its collation. |
| Not supported | tablespaces |

- `storageBytes` has to hold the unpacked backups, the logs and the database at the same time. With incremental backups, that is about twice the size of the database.
- The configuration of the original server is not used. This includes `postgresql.auto.conf` and `shared_preload_libraries`.
- Connections need no password, as with `postgres.restore`. `user` names a superuser in the backup if it is not `postgres`.
- PostgreSQL treats a missing segment or a damaged record as the end of the log. The step therefore compares the end of the replay with the last segment and looks for damaged records. It fails with `INTEGRITY_MISMATCH` if there is one, if a log has an unknown name or appears twice, or if the `.history` file of a newer timeline is missing.
- After a failover, stop the archiving of the old primary. Logs that it wrote after the newer timeline began are refused, because they are not replayed.
- A backup with links, duplicate names or more than a million entries is refused.
- `pg_verifybackup` compares every backup with its `backup_manifest` first. A backup without this file is refused.
- The replay always stops at the recovery point, even if the times in the catalog are too early.

### Making the backups

[examples/point-in-time](https://github.com/edgar4/thawtest/tree/main/examples/point-in-time) has two short shell scripts that write backups, logs and the catalog into the folder `BACKUPS`. The container tests of Thawtest use the same scripts.

```sh
# postgresql.conf
archive_mode = on
archive_timeout = 5min
archive_command = 'BACKUPS=/backups/db /opt/backup/archive-wal.sh %p %f'
```

```sh
export BACKUPS=/backups/db
/opt/backup/base-backup.sh sunday
/opt/backup/base-backup.sh monday sunday   # incremental; needs summarize_wal = on
```

Only the user that runs them, usually `postgres`, can read the files; give the user of Thawtest read access, for example with an ACL. The scripts do not copy anything to another machine and delete nothing. Tools such as pgBackRest or WAL-G have formats of their own; use their restore command in a [plugin](plugins.md).

## Files

`archive.extract` restores incremental archives of GNU tar with the format `tar.gz-incremental`:

```sh
tar --listed-incremental=/backups/site/state -czf /backups/site/monday.tar.gz -C /srv/site .
```

```yaml
    - id: files
      adapter: archive.extract
      config:
        source: site              # a source with a chain
        destination: restored
        format: tar.gz-incremental
```

Every archive lists the content of all folders. The step uses these lists to restore exactly the files of the last archive, also after files were deleted and folders were renamed. If the archives do not fit together, it ends with `INTEGRITY_MISMATCH`. Keep the default format of GNU tar: with `--format=posix`, a folder can have at most about 1 MiB of names.

## Several systems

A database and the files that belong to it are rarely backed up at the same second. `objectives.skew` limits how far the recovery points of all sources may lie apart:

```yaml
spec:
  recoveryPoint: {age: 1h}
  objectives:
    rpo: 15m
    skew: 1m
```

- A source whose transaction logs cover the recovery point reaches it exactly. Two of them have a skew of 0.
- A source without logs has the time of its last backup, so the skew shows how much newer the database is than the files.
- A larger skew than allowed is `OBJECTIVE_MISSED` (exit code 4). With `skew`, the RPO of several sources can be evaluated without a `consistencyGroup`.

A small skew is not proof that the data fits together. Check that too, for example with a query for records whose files are missing.

## Limits

- MySQL and MariaDB: `mysql.restore` loads dumps. Replaying binary logs is not supported.
- The times come from the catalog and are not verified, apart from the moment at which PostgreSQL stops the replay.
