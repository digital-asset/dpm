# Release of Dpm

Unreleased Changes since last tagged release (1.1.3)

## Fixes

- Expand environment variables in `multi-package.yaml`, matching `daml.yaml`, and report undefined variables before parsing.
- Git `.dar` dependencies with `?path=` no longer clone the repository when the git server supports partial fetch (GitHub and GitLab do). `dpm` fetches the commit and its directory listings without file contents, then only the `.dar` file. The cached file, its location and the pinned commit are the same as before. A missing file, a directory or a missing branch or tag is reported without cloning. `dpm` still clones the repository when the server doesn't support partial fetch, when the transfer is refused or breaks, or when the path needs a checkout (for example a symlink).
- Git `.dar` dependencies are now verified before they are reused from the cache. `dpm` records the SHA-256 of each `.dar` it caches (repository files and release assets) in a `.digest` file next to it. `dpm install package`, `dpm update` and `dpm add dar` fetch the file again when it no longer matches that digest, or when it was cached by an older `dpm` that recorded none; the cached file is only replaced once the new copy has arrived. A release asset that comes back with a digest other than the recorded one is refused, because it changed upstream. If none was recorded, it replaces the cached file and `dpm` warns when they differ. `dpm build` and `dpm resolve` never fetch, so they report the mismatch and ask for `dpm install package`. With `DPM_LOCKFILE_ENABLED=true`, a git `.dar` listed under `dependencies` is also checked against its digest in `dpm.lock`; `dpm.lock` does not record `data-dependencies`, so those are only checked against the `.digest` file.

## Additions

- Add `dpm version --show-components [version-or-tag]` to inspect SDK components (active SDK by default), with table or JSON output without installing the SDK.

## Removal / Deprecated
