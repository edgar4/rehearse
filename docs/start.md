---
title: Get started
description: Install Rehearse, run the demo, and test your own backup in a few minutes.
---

# Get started

## 1. Install

You need [Go](https://go.dev/dl/) 1.21 or newer. It fetches the exact version it needs by itself.

```sh
go install github.com/edgar4/rehearse/cmd/rehearse@latest
```

If your shell does not find `rehearse` afterwards, add the folder `bin` below the output of `go env GOPATH` to your `PATH`.

## 2. Run the demo

```sh
rehearse demo
```

This creates the folder `rehearse-demo` with a small made-up backup and a plan, and runs it. You should see `PASSED`.

## 3. Test your own backup

You need a tar.gz file. Here it is `/backups/site.tar.gz`.

```sh
rehearse init --backup /backups/site.tar.gz
rehearse run --allow-source-root /backups
```

`init` writes a plan to `rehearse.yaml`. `--allow-source-root` names the only folder that the run may read backups from.

## 4. Check what matters

The new plan checks only that one file is there. Open `rehearse.yaml` and list the files that you could not do without:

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

A backup that restored once can be broken tomorrow. Keep the plan in version control and run it regularly:

- with cron or your CI system, because a run that does not pass ends with an [exit code](results.md#exit-codes) other than 0
- or with the built-in [schedules and dashboard](schedules.md)

## If it does not work

| Message | What to do |
|---|---|
| `POLICY_DENIED: the backup is not below a folder that was approved` | Give the folder of the backup with `--allow-source-root`. |
| `archive entry … is a link` | Links are refused, because they can point anywhere. `tar -h` stores the files behind symbolic links instead. |
| `LIMIT_EXCEEDED` | Raise `maxBytes` or `maxFiles` in the plan. |
| `TIMEOUT` | Raise `maxDuration`, or the `timeout` of the step. |
| `INCONCLUSIVE` | Something could not be determined, often the [age of the backup](plans.md#recovery-point-metadata). |

`rehearse doctor` checks what this machine can do.

Next: [write a plan](plans.md), or [restore a whole application](applications.md).
