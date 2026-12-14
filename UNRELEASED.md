# Release of Dpm

Unreleased Changes since last tagged release (1.1.3)

## Fixes

- Expand environment variables in `multi-package.yaml`, matching `daml.yaml`, and report undefined variables before parsing.

## Additions

- New `dpm cache prune` command removes cached content that is no longer needed: raw OCI layers (the extracted copies are what dpm uses) and components not referenced by any installed SDK. Use `--dars` to also remove cached dars, `--all` to remove everything except dpm itself, and `--dry-run` to preview.
- New `dpm install --prune-all` removes everything in the cache directory except dpm itself, then installs as usual.
- `dpm uninstall <version>` now also removes that SDK's components from the cache, unless another installed SDK still uses them.

- Installs no longer keep a second, raw copy of pulled OCI blobs in `cache/oci-layout`; only the extracted files are stored. Set `DPM_KEEP_OCI_LAYERS=1` to keep the old behaviour. Blobs from earlier versions can be removed with `dpm cache prune`.

## Removal / Deprecated
