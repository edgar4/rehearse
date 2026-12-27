---
title: Test a MySQL backup
headline: How to test a MySQL or MariaDB backup
description: Check that a mysqldump or mariadb-dump file is complete and really restores. The manual way with the mysql client, and the automatic way with two commands.
---

# How to test a MySQL or MariaDB backup

Load the dump into an empty database that is not your live one, and query the data. If it loads without an error and the numbers are right, the backup works.

## By hand

First see whether the file is complete. `mysqldump` ends a finished dump with a line that starts with `-- Dump completed`:

```sh
gzip -t shop.sql.gz
gunzip -c shop.sql.gz | tail -1
```

If that line is missing, the dump was cut off, or made with `--compact` or `--skip-comments`. If it is there, load the dump into an empty database, on a machine where nothing can go wrong:

```sh
mysql -e "CREATE DATABASE restore_test"
gunzip -c shop.sql.gz | mysql restore_test
```

First look for lines that start with `USE` or `CREATE DATABASE`. Dumps made with `--databases` have them, and would load into the database named there instead of `restore_test`.

Then ask for something that you know, and remove the copy:

```sh
mysql restore_test -e "SELECT COUNT(*), MAX(created_at) FROM orders"
mysql -e "DROP DATABASE restore_test"
```

For MariaDB, the programs are called `mariadb` and `mariadb-dump`.

## With two commands

[Thawtest](start.md) does the same without touching a server of yours. It needs Docker, on a machine that you set aside for such tests.

```sh
thawtest init --backup shop.sql.gz
thawtest run
```

`init` reads whether the dump comes from MySQL or MariaDB and which version it needs, and writes a short plan to `thawtest.yaml`. `run` starts an empty server without any network access, loads the dump, checks it, measures how long that took, and removes everything again.

Add the queries that matter to you to the `checks` of the plan:

```yaml
    - id: orders
      adapter: mysql.query
      config:
        service: db
        database: app
        query: SELECT COUNT(*) > 48000 FROM orders
        expected: "1"
    - id: newest-order
      adapter: mysql.query
      config:
        service: db
        database: app
        query: SELECT MAX(created_at) > NOW() - INTERVAL 26 HOUR FROM orders
        expected: "1"
```

The second one fails if the backup job has quietly been saving an old state. The test server uses UTC, so allow for the difference if your `DATETIME` columns hold local time.

## Common questions

### Does mysqldump check that the backup works?

No. It reports whether it could write the dump. Whether that file restores is only known after a restore.

### What does mysqldump leave out?

Stored procedures and functions need `--routines`, and scheduled events need `--events`. Add `--single-transaction` for a consistent state of InnoDB tables without locking them. A restore test finds what is missing only if a check asks for it.

### Can I test a dump of several databases?

`thawtest init` works with a dump of one database, made without `--databases` or `--all-databases`. Make one dump per database.

### Does it work with phpMyAdmin exports?

Yes, if the export holds one database and does not create it.

Next: [run the test every night](automate-restore-tests.md).
