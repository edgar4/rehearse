---
title: Get started
headline: Install Thawtest and test your first backup
description: Install Thawtest on Linux, macOS or Windows, run the demo, and test a backup of your own files or database in a few minutes.
---

# Get started

## 1. Install

### Download

Set `system` to `darwin_arm64` (Mac with Apple silicon), `darwin_amd64` (Mac with Intel), `linux_amd64` or `linux_arm64`:

```sh
system=darwin_arm64
curl -fL https://github.com/edgar4/thawtest/releases/download/v0.1.0-alpha.7/thawtest_0.1.0-alpha.7_$system.tar.gz | tar xz
sudo mkdir -p /usr/local/bin
sudo mv thawtest_0.1.0-alpha.7_$system/thawtest /usr/local/bin/
```

On Windows, unpack the `windows_amd64.zip` file from the [releases](https://github.com/edgar4/thawtest/releases) and put `thawtest.exe` into a folder on your `PATH`.

The programs have no Apple or Microsoft certificate, so your system may warn about files that you downloaded with a browser. To prove that a downloaded archive was built from this repository, use the [GitHub CLI](https://cli.github.com):

```sh
gh attestation verify FILE --repo edgar4/thawtest
```

### Or build it with Go

With [Go](https://go.dev/dl/) 1.21 or newer, which fetches the exact version it needs by itself:

```sh
go install github.com/edgar4/thawtest/cmd/thawtest@latest
```

If your shell does not find `thawtest` afterwards, add the folder `bin` below the output of `go env GOPATH` to your `PATH`.

## 2. Run the demo

```sh
thawtest demo
```

This creates the folder `thawtest-demo` with a small made-up backup and a plan, and runs it. You should see `PASSED`.

## 3. Test your own backup

### Files

You need a tar.gz file. Here it is `/backups/site.tar.gz`.

```sh
thawtest init --backup /backups/site.tar.gz
thawtest run
```

`init` writes a plan to `thawtest.yaml`. `run` shows which folder it wants to read, and starts when you agree.

### A database

You need [Docker](https://docs.docker.com/get-docker/) and a dump of one PostgreSQL, MySQL or MariaDB database, from `pg_dump`, `mysqldump`, `mariadb-dump` or phpMyAdmin. Dumps compressed with gzip and the `custom` format of `pg_dump` work too.

```sh
thawtest init --backup /backups/shop.sql.gz
thawtest run
```

`init` finds out which server the dump needs. `run` shows which images it wants to download and start, and asks you to confirm that this machine is set aside for such tests, because containers share its kernel.

Dumps with PostGIS or pgvector get an image that has them. The PostGIS image exists only for amd64 processors, so not for Apple silicon. For any other extension that is not part of PostgreSQL, name an image that has it: `thawtest init --backup FILE --image NAME@sha256:DIGEST`.

The plan checks that one table has rows. Add what matters to you:

```yaml
  checks:
    - id: orders
      adapter: sql.query # mysql.query for MySQL and MariaDB
      config:
        service: db
        database: app
        query: SELECT count(*) > 48000 FROM orders
        expected: "t" # "1" for MySQL and MariaDB
```

## 4. Check what matters

A new plan for files checks only that one of them is there. Open `thawtest.yaml` and list the files that you could not do without:

```yaml
  checks:
    - id: database
      adapter: file.exists
      config:
        path: restored/data/app.db
    - id: settings
      adapter: file.sha256
      config:
        path: restored/config/settings.json
        expected: 0f3c… # shasum -a 256 settings.json
```

`restored` is the folder that the archive is unpacked into. Run it again after every change.

## 5. Make it a habit

A backup that restored once can be broken tomorrow. Keep the plan in version control and run it regularly. A script cannot answer questions, so give your approval with flags; `thawtest plan` lists the ones that your plan needs.

- with cron or your CI system, because a run that does not pass ends with an [exit code](results.md#exit-codes) other than 0
- or with the built-in [schedules and dashboard](schedules.md)

## If it does not work

| Message | What to do |
|---|---|
| `POLICY_DENIED: the backup is not below a folder that was approved` | Approve the folder when `run` asks, or in a script with `--allow-source-root`. |
| `archive entry … is a link` | Links are refused, because they can point anywhere. `tar -h` stores the files behind symbolic links instead. |
| `PostgreSQL could not restore the dump` | The dump is damaged, or needs an extension that the image lacks. Name another one with `init --image`. |
| `an image of the plan is not on this machine` | Run `thawtest run` at a terminal and agree to the download, or use `docker pull`. |
| `this image does not exist for the processor of this machine` | Test on a machine with another processor, or name another image with `init --image`. |
| `LIMIT_EXCEEDED` | Raise `maxBytes`, `maxFiles` or, for a database, `storageBytes` in the plan. If the message is about free space, free some, or choose a state folder on another disk with `--state-dir`. |
| `TIMEOUT` | Raise `maxDuration`, or the `timeout` of the step. |
| `INCONCLUSIVE` | Something could not be determined, often the [age of the backup](plans.md#recovery-point-metadata). |

`thawtest doctor` checks what this machine can do.

Next: [write a plan](plans.md), or [restore a whole application](applications.md).
