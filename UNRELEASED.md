# Release of Dpm

Unreleased Changes since last tagged release (1.1.5)

## Fixes


## Additions
Various commands added to clean up DPM related cache directories
- `dpm uninstall <version>` now also removes that SDK's components from the cache, unless another installed SDK, or the project in the current directory, still uses them. Other projects can restore theirs by running `dpm install`.
- `dpm cache prune-all` removes everything in the cache directory except dpm itself
- `dpm cache prune-non-sdk` removes cached content that is no longer needed: raw OCI layers (the extracted copies are what dpm uses) and components not referenced by any installed SDK.  Additional sub-options include 
  - --dars to also remove cached dars, 
  - --all to remove everything except dpm itself
  - --dry-run to preview.

CAVEAT : the two cache pruning commands may prune aggressively and remove for opt-in components, but those components can always be installed again running `dpm install` in the relevant project directory


## Removal / Deprecated
