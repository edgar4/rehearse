---
title: Compatibility
headline: Platforms, versions and migration
description: Versions of the formats that Thawtest uses, how to migrate plans, the deprecation policy, and the platforms it runs on.
---

# Compatibility

Thawtest uses [semantic versions](https://semver.org). Before version 1.0, a minor version may contain breaking changes, which its release notes name. A patch version never does.

These have their own version:

| Format | Written | Also read | Where it is |
|---|---|---|---|
| Plans | `thawtest/v1alpha3` | `thawtest/v1alpha2`, `thawtest/v1alpha1` | `apiVersion` |
| Reports | `1alpha2` | `1alpha1` | `schemaVersion` |
| Rehearsals | `thawtest/v1alpha2` | | `apiVersion` |
| Rehearsal reports | `1alpha2` | | `schemaVersion` |
| Plugin manifests | `2` | `1` | `manifestVersion` |
| Plugin protocol | `2` | `1` | agreed at the start of every operation |
| Source metadata | no version | | new optional fields can be added |
| Backup catalogs | written by you | `1` | `version` |
| State folder | `1` | | the file `format` |
| Local API | `v1alpha1` | | the path |

`thawtest version` prints the versions of the installed program. The schemas of every version are in [schemas](https://github.com/edgar4/thawtest/tree/main/schemas).

## Rules

- A version that Thawtest does not know is refused with `VERSION_UNSUPPORTED`. It never guesses.
- Thawtest and a plugin use the newest protocol version that both know. [How to move a plugin](plugins.md#protocol-1).
- The schema of a released version never changes, not even by an optional field. Every change needs a new version. The digests of released schemas are tested.
- All machines of a [rehearsal](machines.md) need versions of Thawtest that write the same report version. Otherwise the member ends with `VERSION_UNSUPPORTED`.
- An older plan that is still read keeps its meaning and its digest. It is not converted in memory, so registrations and schedules survive an update of Thawtest.
- The defaults of a plan version never change either, because they are part of the digest.
- Settings that built-in adapters got after a plan version was released need a newer plan version. Adapters that are new, and plugins, can be used in every version.
- A new plan version comes with a migration from every version that can still be read.
- The meaning of exit codes and of error codes in reports does not change within a version. New error codes may be added.
- A new version of the state folder must be able to read the one before it. This is tested with a stored folder of every earlier format. Older programs refuse a newer folder.
- Go packages below `pkg` may change before version 1.0. Packages below `internal` are private.

## Migrating plans

```sh
thawtest migrate -f thawtest.yaml          # says what would change
thawtest migrate -f thawtest.yaml --write  # changes the file
```

Only the necessary characters change; comments and formatting stay. The result is validated before the file is replaced. The digest of the plan changes with its version, so a registered plan has to be [registered again](schedules.md).

| From | To `thawtest/v1alpha3` |
|---|---|
| `thawtest/v1alpha2` | `apiVersion` changes, and nothing else about the plan. Afterwards you can remove [every field that only states a default](plans.md#fields-of-spec). |
| `thawtest/v1alpha1` | `apiVersion` changes. Checks can be gates. `maxParallel` had no effect before and now has one; `migrate` tells you if it is greater than 1. |
| `rehearse/v1alpha1` | The same. This version, from before the project was renamed, can only be migrated, not run. |

## Deprecation

- A plan, plugin protocol or manifest version is deprecated when its successor is released. Thawtest then warns whenever it is used.
- Before version 1.0, a deprecated version keeps working for at least two further minor versions and six months. From version 1.0 on, it keeps working until the next major version, and for at least twelve months.
- The removal is announced in the [changelog](https://github.com/edgar4/thawtest/blob/main/CHANGELOG.md) at least one minor version ahead. `thawtest migrate` still reads a version after it can no longer be run.
- Stored reports and state folders stay readable without a time limit.
- An exception is a version that cannot be used safely. It is removed at once, with a security advisory.

| Deprecated | Since | Works at least until |
|---|---|---|
| Plans `thawtest/v1alpha1` | 0.1.0-alpha.3 | 0.3.0, and six months after 0.1.0 |
| Plans `thawtest/v1alpha2` | 0.1.0-alpha.5 | 0.3.0, and six months after 0.1.0 |
| Plugin protocol `1` and manifests `1` | 0.1.0-alpha.3 | 0.3.0, and six months after 0.1.0 |

## Platforms

| Platform | Files | Applications | Plugins |
|---|---|---|---|
| Linux, amd64 and arm64 | yes | yes, with a local Docker engine | yes |
| macOS, amd64 and arm64 | yes | yes, with a local Docker engine | yes |
| Windows, amd64 | yes | not tested | yes, as `.exe` programs |

Every change is tested on Linux amd64 and arm64, macOS arm64 and Windows amd64. The build for macOS amd64 is only compiled. Applications are tested on Linux amd64 and arm64, except for PostGIS, whose images exist only for amd64.

Not supported:

| Not supported | What happens |
|---|---|
| Docker with Windows containers, on another machine, or older than version 28 | the plan is refused with `CAPABILITY_UNAVAILABLE` |
| Script plugins on Windows, such as the Python sample | the manifest must list the platform; otherwise the installation is refused |
| Other systems and architectures | no build is provided |
| State directories on network file systems | not refused, but not tested |

Differences on Windows: folder entries cannot be flushed to disk separately, so the last event before a power failure can be lost. Ctrl-Break stops a program that runs in its own process group.
