# Avoiding duplicate copies of OCI content in the dpm cache

Status: step 1 implemented (installs no longer write raw blobs); step 2 is a proposal.

## Today

Every component / dar install stores its bytes twice:

1. `cache/oci-layout/blobs/sha256/<digest>`: raw blobs, written by `ocicache.CachedTarget` (an `oci.Store` wrapped by
   `pkg/ocicache/cache`) while `oras.Copy` pulls.
2. `cache/components/<name>/<version>` or `cache/dars/...`: the files extracted by the oras `file.Store` destination.
   These paths are the ones `dpm resolve` hands out.

Nothing reads (1) after (2) exists, except to skip a network round-trip when the same digest is pulled again into a
different destination (e.g. same component under another SDK version dir).

## Step 1: stop keeping the raw copy (implemented)

Installs now pull through `ocicache.InstallTarget`, which returns the remote source unwrapped, so nothing is written to
`cache/oci-layout` and each artifact exists on disk once (extracted). This covers remote and local pullers and dar pulls.

- `DPM_KEEP_OCI_LAYERS=1` restores the old behaviour (raw blobs kept) for anyone who wants offline re-pulls.
- Left on `ocicache.CachedTarget` on purpose: `repo promote` and `sdk-bundle` creation, where the blob cache is the point.
- Blobs left over from earlier dpm versions are removed by `dpm cache prune`.

Trade-off: pulling a digest that was already seen (e.g. the same component under another SDK version) now hits the
registry again instead of the layout cache. Installed content is unaffected.

## Step 2: unpack once, address by digest (the "side quest")

Goal: one physical copy, keyed by layer digest, and `dpm resolve` points at it.

Sketch:

- Add `cache/oci-layout/unpacked/<alg>/<layer-digest>/` next to `blobs/` (not inside `blobs/`, which must stay a
  valid OCI layout so `oci.Store` keeps working). Extract each layer there once, then delete its tarball blob.
- A component is a manifest whose layers are titled files/dirs. Materialise
  `cache/components/<name>/<version>` as a thin directory that links to the unpacked layers
  (symlinks on unix, hardlinks/junctions on Windows where symlinks need privileges). `dpm resolve` output
  stays a stable path, so no resolver changes.
- Layers shared by several components / versions are stored once, which is where the real saving comes from.
- GC becomes mark-and-sweep over digests: roots are the manifests of installed SDKs and project-pinned
  components; an unpacked layer with no remaining referrer is removed. `cacheprune` already has the keep-set
  computation (`KeepPaths`); it would walk manifests to layers instead of paths.

Open questions to settle before building:

- Whether the published layers are plain tar layers or oras "title + unpack" layers. umoci / containerd's unpackers
  target rootfs images (whiteouts, ownership), so they may be heavier than needed; reusing oras' extraction with its
  path-traversal checks might be enough. Worth verifying against what `pkg/ocipusher` actually publishes.
- Binaries are executed from the cache and keep permissions via `PreservePermissions`; the unpack step must preserve modes.
- Anything that writes into a component dir after install would write into shared storage. Make the unpacked layers read-only.
- `cache/index.json` (digest -> name/version) is still needed for `oci://...@sha256` URIs, or it can be replaced by
  the digest-keyed layout itself.
