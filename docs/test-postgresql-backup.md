---
title: Test a PostgreSQL backup
headline: How to test a PostgreSQL backup
description: Check that a pg_dump file really restores. The manual way with pg_restore and SQL, and the automatic way with two commands, including PostGIS and pgvector.
---

# How to test a PostgreSQL backup

Restore the dump into an empty database that is not your live one, stop at the first error, and query the data. If the restore succeeds and the numbers are right, the backup works. Everything less, such as looking at the size of the file or listing its contents, only shows that a file exists.

## By hand

You need a PostgreSQL server of the same or a newer major version, on a machine where nothing can go wrong.

For a dump in the `custom` format, made with `pg_dump --format custom`:

```sh
createdb restore_test
pg_restore --exit-on-error --no-owner --dbname restore_test shop.dump
```

For a plain SQL dump:

```sh
createdb restore_test
psql --set ON_ERROR_STOP=1 --single-transaction --dbname restore_test --file shop.sql
```

Without `--exit-on-error` and `ON_ERROR_STOP`, both programs carry on after an error, and it is easy to miss that a table is not there.

Then ask for something that you know:

```sh
psql --dbname restore_test --command "SELECT count(*), max(created_at) FROM orders"
```

The count shows that the data is there, and the newest row shows how old it is. Remove the copy afterwards with `dropdb restore_test`.

## With two commands

[Thawtest](start.md) does the same without touching a server of yours. It needs Docker, on a machine that you set aside for such tests.

```sh
thawtest init --backup shop.dump
thawtest run
```

`init` reads which server version and extensions the dump needs, and writes a short plan to `thawtest.yaml`. `run` starts an empty server without any network access, restores the dump, checks it, measures how long that took, and removes everything again.

Add the queries that matter to you to the `checks` of the plan:

```yaml
    - id: orders
      adapter: sql.query
      config:
        service: db
        database: app
        query: SELECT count(*) > 48000 FROM orders
        expected: "t"
    - id: newest-order
      adapter: sql.query
      config:
        service: db
        database: app
        query: SELECT max(created_at) > now() - interval '26 hours' FROM orders
        expected: "t"
```

The second one fails if the backup job has quietly been saving an old state.

## Common questions

### Does pg_dump check that the backup works?

No. It reports whether it could write the dump. Whether that file restores is only known after a restore.

### Is pg_verifybackup enough?

It checks the files of a physical backup from `pg_basebackup` against its manifest. It does not start the server or read your data, and it does not work for dumps. The [PostgreSQL documentation](https://www.postgresql.org/docs/current/app-pgverifybackup.html) recommends test restores as well.

### Why does the restore say that a role does not exist?

A dump of one database does not contain the roles of the server. By hand, use `--no-owner` or restore the output of `pg_dumpall --globals-only` first. Thawtest creates the roles that a dump names.

### What if the dump needs PostGIS or pgvector?

The server for the test needs them too. `thawtest init` recognizes both and picks an image that has them. The PostGIS image does not run on Apple silicon. For other extensions, use `--image`.

### Can I test a physical backup or point-in-time recovery?

Yes, see [point-in-time recovery](point-in-time.md#postgresql).

Next: [run the test every night](automate-restore-tests.md).
