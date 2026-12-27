<h1 align="center">
  <a href="https://thawtest.edgar.co.ke/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/assets/banner-dark.webp">
      <img src="docs/assets/banner-light.webp" alt="Thawtest. Prove your backups restore." width="100%">
    </picture>
  </a>
</h1>

<div align="center">

[![CI](https://github.com/edgar4/thawtest/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/edgar4/thawtest/actions/workflows/ci.yml?query=branch%3Amain)
[![License](https://img.shields.io/github/license/edgar4/thawtest)](LICENSE)

[Documentation](https://thawtest.edgar.co.ke/) · [Get started](https://thawtest.edgar.co.ke/start.html) · [Plans](https://thawtest.edgar.co.ke/plans.html) · [Applications](https://thawtest.edgar.co.ke/applications.html) · [Plugins](https://thawtest.edgar.co.ke/plugins.html)

Guides: [test a PostgreSQL backup](https://thawtest.edgar.co.ke/test-postgresql-backup.html) · [test a MySQL backup](https://thawtest.edgar.co.ke/test-mysql-backup.html) · [automate restore tests](https://thawtest.edgar.co.ke/automate-restore-tests.html) · [compare tools](https://thawtest.edgar.co.ke/compare.html)

</div>

Thawtest is a free command-line tool. It restores a backup in a private, temporary place, checks the result, tells you how long it took, and deletes the copy again. Your backup and your live systems are not changed.

## Why Thawtest?

A finished backup job shows only that a file was written. It does not show that the file is complete, that the database in it loads, that the application starts with it, or that all this is fast enough. Without a test, you find out during an outage.

Thawtest makes that test a file and one command, so you can run it every night.

## Try it

[Download it](https://thawtest.edgar.co.ke/start.html#1-install) for Linux, macOS or Windows, or install it with [Go](https://go.dev/dl/) 1.21 or newer:

```sh
go install github.com/edgar4/thawtest/cmd/thawtest@latest
thawtest demo
```

The demo makes a small backup, restores it and checks it:

```text
filesystem-demo: PASSED (exit 0)

step       extract         passed
check      file-present    passed
check      file-integrity  passed
check      nested-present  passed
objective  recovery time   passed     44ms, at most 30s allowed
objective  backup age      passed     871ms, at most 24h0m0s allowed
cleanup                    completed
```

Now your own backup:

```sh
thawtest init --backup /backups/site.tar.gz
thawtest run
```

The first command writes a short plan, `thawtest.yaml`. The second shows what it wants to read, and starts when you say yes. Add what matters to you to the plan, and keep it with your code.

It works the same for a dump of a PostgreSQL, MySQL or MariaDB database. That needs Docker. Thawtest picks the right server and asks before it downloads it. [Get started](docs/start.md) shows how.

## What it can test

- **Files** - unpack a tar.gz archive and check what is in it.
- **Databases** - load a PostgreSQL, MySQL or MariaDB dump and run queries on it, or [go back to an exact moment](https://thawtest.edgar.co.ke/point-in-time.html) with incremental backups and logs.
- **Applications** - start your application with the restored data, in containers without a way out to the network.
- **Several machines** - run the plans of [several machines](https://thawtest.edgar.co.ke/machines.html) as one test, over SSH.
- **Backup storage** - read from a folder or from S3-compatible storage.
- **Anything else** - add steps and checks with [plugins](docs/plugins.md) in any language.

It can also run on a [schedule](docs/schedules.md), with a dashboard on your own machine.

## Good to know

- **Early development.** Only alpha versions exist, and formats can still change. Use copies of your backups.
- **Passed** means that this backup was restored on this machine and that your checks passed. It says nothing about what no check looked at.
- Restore only applications that you trust, on a machine set aside for it. [Security](SECURITY.md) explains the limits.

## Contributing

Bug reports and pull requests are welcome. See the [contributing guide](CONTRIBUTING.md), the [changes](CHANGELOG.md) and the [security policy](SECURITY.md).

## License

[Apache-2.0](LICENSE)
