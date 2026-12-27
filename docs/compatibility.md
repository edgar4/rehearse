---
title: Compatibility
description: Versions of the formats that Thawtest uses, and the platforms it runs on.
---

# Compatibility

Thawtest uses [semantic versions](https://semver.org). Before version 1.0, a minor version may contain breaking changes, which its release notes name. A patch version never does.

These have their own version:

| Format | Version | Where it is |
|---|---|---|
| Plans | `thawtest/v1alpha1` | `apiVersion` |
| Reports | `1alpha1` | `schemaVersion` |
| Plugin manifests | `1` | `manifestVersion` |
| Plugin protocol | `1` | agreed at the start of every operation |
| State folder | `1` | the file `format` |
| Local API | `v1alpha1` | the path |

## Rules

- A version that Thawtest does not know is refused. It never guesses.
- While a version contains `alpha`, fields may be added, changed or removed between minor versions. Once it does not, only optional additions are allowed; everything else needs a new version.
- The meaning of exit codes and of error codes in reports does not change within a version. New error codes may be added.
- A new version of the state folder must be able to read the one before it. This is tested with a stored folder of every earlier format. Older programs refuse a newer folder.
- Go packages below `pkg` may change before version 1.0. Packages below `internal` are private.

## Platforms

| Platform | Files | Applications | Plugins |
|---|---|---|---|
| Linux, amd64 and arm64 | yes | yes, with a local Docker engine | yes |
| macOS, amd64 and arm64 | yes | yes, with a local Docker engine | yes |
| Windows, amd64 | yes | not tested | yes, as `.exe` programs |

Every change is tested on Linux amd64, macOS arm64 and Windows amd64. The other two builds are only compiled. Applications are tested on Linux amd64.

Not supported:

| Not supported | What happens |
|---|---|
| Docker with Windows containers, on another machine, or older than version 28 | the plan is refused with `CAPABILITY_UNAVAILABLE` |
| Script plugins on Windows, such as the Python sample | the manifest must list the platform; otherwise the installation is refused |
| Other systems and architectures | no build is provided |
| State directories on network file systems | not refused, but not tested |

Differences on Windows: folder entries cannot be flushed to disk separately, so the last event before a power failure can be lost. Ctrl-Break stops a program that runs in its own process group.
