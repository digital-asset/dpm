# Release of Dpm

Unreleased Changes since last tagged release (1.1.3)

## Fixes

- Git `.dar` dependencies with `?path=` no longer clone the repository when the git server supports partial fetch (GitHub and GitLab do). `dpm` fetches the commit and its directory listings without file contents, then only the `.dar` file. The cached file, its location and the pinned commit are the same as before. A missing file, a directory, an empty file or a missing branch or tag is reported without cloning. Servers without partial fetch support are cloned as before.

## Additions

## Removal / Deprecated
