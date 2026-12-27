---
title: Compare tools
headline: Backup restore testing tools compared
description: How Thawtest compares with AWS Backup restore testing, Databasus, BackupDrill, SafeGrd and pgBackRest verify, and when each is the better choice.
---

# Backup restore testing tools compared

The other tools here make backups and test their own. Thawtest makes none. It tests files that already exist, such as a dump, an archive or a chain of increments, whatever made them. It can also start your application on the restored data.

This page is written by the Thawtest project, from the public documentation of the other tools, read on 27 December 2026. None of them was run for it. [Report a mistake](https://github.com/edgar4/thawtest/issues).

| Tool | Tests | Restores | Your own checks | Price |
|---|---|---|---|---|
| **Thawtest** | PostgreSQL, MySQL and MariaDB dumps, physical PostgreSQL backups, tar.gz files, plugins | yes, in containers without network access, or a folder for files | SQL, HTTP, files, commands | free, Apache-2.0 |
| [AWS Backup](https://docs.aws.amazon.com/aws-backup/latest/devguide/restore-testing.html) | recovery points of AWS services, such as RDS, EBS, EC2 and S3 | yes, as AWS resources | [through events](https://docs.aws.amazon.com/aws-backup/latest/devguide/restore-testing-validation.html), for example with Lambda | [per test and restored data](https://aws.amazon.com/backup/pricing/) |
| [Databasus](https://databasus.com/restore-verification) | backups of databases that it manages | yes, in containers on your machine | not documented; compares sizes and counts tables and rows | free, Apache-2.0 |
| [BackupDrill](https://github.com/backupdrill/cli) | its own backups of Supabase | yes, in a container | a command | free command line, MIT; hosted service |
| [SafeGrd](https://safegrd.dev/docs/verify) | its own backups of databases, files and more | yes, in a sandbox database; the in-memory mode only replays and counts | SQL and commands | [free and paid plans](https://safegrd.dev/pricing); Business Source License |
| [pgBackRest `verify`](https://pgbackrest.org/command.html) | its own repository | none described; checks whether backups and archives are valid | none described | free, MIT |

## Which one fits

- **Everything is in AWS Backup:** use its restore testing. It knows your recovery points and needs no further machine.
- **You are looking for a tool that makes backups as well:** Databasus, SafeGrd, or BackupDrill for Supabase.
- **You use pgBackRest:** run `verify` often, because it is cheap, and restore from time to time as well.
- **You already have backups, from any tool, and want proof that they restore:** Thawtest.
- **You need to know that the application works, not only the database:** Thawtest starts it on the restored data, without a network connection to production.

## What Thawtest does not do

It is an alpha version, and nobody outside the project has reviewed its security yet. It makes no backups, has no hosted service, and has no built-in support for MongoDB or SQL Server. It cannot restore virtual machines.

## Common questions

### What is the difference between verifying and restoring a backup?

Verifying compares files with checksums. It shows that nothing changed since the backup was made. Restoring shows that the backup can become a working system again. A backup that was incomplete from the start passes the first and fails the second.

### Can I use Thawtest next to my backup tool?

Yes. Let your tool make the backup, and [test the file](start.md) that it writes. If the format belongs to the tool, a [plugin](plugins.md) can read it.
