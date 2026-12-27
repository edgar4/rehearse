---
title: Automate restore tests
headline: How to automate backup restore tests
description: Run a restore test after every backup with cron, CI or a built-in schedule, get told when it fails, and measure RTO and RPO.
---

# How to automate backup restore tests

Run a restore test after every backup, let it end with an error if anything is wrong, and have something else notice if it stops running. This page does that with [Thawtest](start.md) and cron. It assumes that you have a plan that passes, from [your first test](start.md), for [PostgreSQL](test-postgresql-backup.md) or for [MySQL](test-mysql-backup.md).

## 1. Give the backup a fixed name and a time

A plan names one file. If your backups have a date in their name, give the newest one a second, fixed name with a hard link. Symbolic links are refused.

```sh
#!/bin/sh
set -e
cd /backups
at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
pg_dump --format custom --file "shop-$at.dump" shop
ln -f "shop-$at.dump" shop.dump
echo "{\"pointId\": \"$at\", \"recoveredAt\": \"$at\"}" > shop.json
```

The last line writes down when the data was saved. Thawtest does not guess that from the date of the file, because copying changes it.

## 2. State how old and how slow is too much

Add two limits to the plan, and the file with the time to its source:

```yaml
  sources:
    - id: dump
      adapter: filesystem
      config:
        path: /backups/shop.dump
        metadata: /backups/shop.json
```

```yaml
  objectives:
    rpo: 26h
    rto: 30m
```

- **RPO** is how much data you may lose. A backup that is older than 26 hours does not pass.
- **RTO** is how long recovery may take. The test measures the restore on this machine; it does not include finding the people or getting new hardware.

## 3. Run it on a schedule

Register the plan once. It asks for your approval and remembers it, so that cron does not have to answer questions:

```sh
thawtest plans add -f /etc/thawtest/shop.yaml
```

Then run it from the crontab of the same user, some time after the backup, by the `name` in the plan:

```sh
PATH=/usr/local/bin:/usr/bin:/bin
30 3 * * * thawtest plans run my-database
```

The first line is needed because cron does not know the `PATH` of your shell. It has to include the folders of `thawtest` and `docker`.

Every result other than passed ends with an [exit code](results.md#exit-codes) other than 0. If the plan is changed later, it is refused until you register it again.

In a CI job, use `thawtest run` with flags instead. `thawtest plan` lists the ones that your plan needs.

If you would rather not use cron, Thawtest has its own [schedules](schedules.md), with a dashboard, webhooks and Prometheus metrics.

## 4. Notice when it stops

The worst failure is a test that no longer runs. Let your monitoring call this as the same user:

```sh
thawtest status --max-age 26h
```

It fails if a registered plan has not passed within the last 26 hours, whatever the reason.

## Common questions

### How often should I test backups?

After every backup, if the restore is short enough. Otherwise as often as you could accept to learn that all backups since the last test are useless.

### Where should the test run?

Not on the machine that makes the backups, and not next to production. The point is to show that the backup is enough by itself. Thawtest asks for a machine that is set aside, because containers share its kernel.

### What should the checks look for?

Something that is wrong if the backup is wrong: the number of rows in your most important table, the age of the newest row, a file that you could not do without. To go further, [start the application](applications.md) on the restored data.
