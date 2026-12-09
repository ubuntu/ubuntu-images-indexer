# Plan: additional `cdimage-sync` sources

> Historical design plan. The current implementation uploads and indexes
> through rclone with S3 credentials instead of the Swift client. See the
> README for the current design.

## Goal

Extend `cmd/cdimage-sync` so it can import two more upstream trees in addition
to the current `rsync://cdimage.ubuntu.com/cdimage` source:

```text
rsync://cdimage.ubuntu.com/releases
rsync://cdimage.ubuntu.com/old-releases/releases/
```

All three feeds must keep producing the same canonical tree
(`{container}/{release}/{product}/{artifact}`), remain add-only, and remain
idempotent.

## What the two trees look like

The observations below come from a live listing on 2026-11-24.

### `releases` (releases.ubuntu.com)

`rsync://cdimage.ubuntu.com/releases` is the `releases.ubuntu.com` tree.

```text
<codename>/<artifact>
<codename>/<artifact>.torrent
<codename>/netboot/...
```

Measured shape:

- 9 real codename directories: `trusty`, `xenial`, `bionic`, `focal`, `jammy`,
  `noble`, `questing`, `resolute`, `stonking`;
- top-level version names (`14.04`, `24.04.5`, ...) are directory symlinks to
  the codename directories;
- 192 `ubuntu-*` artifact/companion paths in the codename directories, of which
  144 are file symlinks into `../.pool/...`;
- one dangling file symlink in the current snapshot:
  `noble/ubuntu-24.04.3-desktop-amd64.iso` points at a `.pool` file that is no
  longer present;
- each codename directory has folder-level `SHA256SUMS` and `SHA256SUMS.gpg`;
- some directories also contain expanded `netboot/` trees, which the sync must
  keep ignoring.

The HTTP base is `https://releases.ubuntu.com`. It follows the symlinks for the
files that still exist, so downloading through the symlink path works. The
dangling symlink fails, as expected.

### `old-releases/releases/` (old-releases.ubuntu.com/releases)

This is a heterogeneous historical archive. The source-relative root contains
codename directories, version symlinks, product directories, `.pool`
directories, source trees, pre-release trees and a nested `releases/` tree.

Measured shape:

- 11,864 listing rows;
- 2,224 symlinks, of which 2,022 are file symlinks (almost all resolve to a
  real file in a nearby `.pool` or product directory);
- after dropping metadata, `.pool`, `source/`, pre-release, `netboot*`,
  `mobile/` and snapshot trees, about 7,000 artifact/companion candidates;
- those collapse to about 6,190 unique artifact/companion identities because
  the same image is often published under several historical path shapes;
- most old series only have `MD5SUMS`/`SHA1SUMS`; about 107 release directories have
  `SHA256SUMS`;
- about 270 artifact/companion paths use ports architectures that the canonical
  parser currently rejects (`hppa`, `ia64`, `sparc`, `armel`, `lpia`).

The source path shapes that matter are:

| Shape | Example | Canonical product |
| --- | --- | --- |
| flat official | `trusty/ubuntu-14.04.6-desktop-amd64.iso` | `ubuntu` / `ubuntu-server` / `ubuntu-wsl` |
| flat product | `kubuntu/10.10/kubuntu-10.10-beta-desktop-amd64.iso` | `kubuntu` |
| product series release | `ubuntustudio/jaunty/release/ubuntustudio-9.04-alternate-amd64.iso` | `ubuntustudio` |
| product releases series release | `lubuntu/releases/disco/release/lubuntu-19.04-desktop-amd64.iso` | `lubuntu` |
| product ports release | `kubuntu/ports/releases/jaunty/release/kubuntu-9.04-alternate-hppa.iso` | `kubuntu` |
| nested official release | `releases/jaunty/release/ubuntu-9.04-dvd-amd64.iso` | `ubuntu` |
| ports official release | `ports/releases/gutsy/release/ubuntu-7.10-alternate-hppa.iso` | `ubuntu` |
| legacy core | `ubuntu-core/releases/precise/release/ubuntu-core-12.04-core-amd64.tar.gz` | deferred |
| mobile / source / pre-release | `mobile/...`, `.../source/...`, `.../alpha-3/...` | ignored |

The HTTP base is `https://old-releases.ubuntu.com/releases`. It serves regular
files and file symlinks normally.

### Consequences for the current pipeline

The existing importer assumes exactly one source and one path grammar:

- `SourceFile` has no source identity;
- `Select`/`IsReleasedPath`/`classifyPath` only understand
  `<product>/releases/<dir>/release/<file>` and `ubuntu-core/<major>/stable/...`;
- `Select` drops every symlink, which would discard most of the `releases`
  artifacts and a large part of `old-releases`;
- map keys (`sizeByPath`, `serials`, `sumsSource`) are bare paths that collide
  across sources;
- ISO serials are read without a fallback, and many old ISOs will not carry a
  usable `.disk/info`;
- the canonical architecture list rejects the historical ports architectures;
- verification always assumes `vfs.LayoutCDImage`.

## Canonical mapping

For every source shape, normalise to the existing `candidate` fields
`{product, seriesDir, file}` and reuse the current filename parser and object
builder:

```text
<seriesDir>/<file>                                  -> product ubuntu, seriesDir = first segment
<product>/<seriesDir>/<file>                        -> product, seriesDir
<product>/<seriesDir>/release/<file>                -> product, seriesDir
<product>/releases/<seriesDir>/release/<file>       -> product, seriesDir
<product>/ports/releases/<seriesDir>/release/<file> -> product, seriesDir
releases/<seriesDir>/release/<file>                 -> product ubuntu
ports/releases/<seriesDir>/release/<file>           -> product ubuntu
```

Product normalisation:

- source product `releases` -> `ubuntu`;
- source product `ports` -> `ubuntu`;
- source product `ubuntu-server` -> `ubuntu` (the existing `-server` suffix
  rule then produces canonical product `ubuntu-server`);
- source product `ubuntu` keeps the existing `live-server`, `server`,
  `preinstalled-server` and `wsl` conversions.

Examples:

```text
noble/ubuntu-24.04.5-desktop-amd64.iso
-> noble / 24.04.5 / ubuntu / ubuntu_desktop_24.04.5_amd64_<serial>.iso

jammy/ubuntu-22.04.5-live-server-amd64.iso
-> jammy / 22.04.5 / ubuntu-server / ubuntu-server_live_22.04.5_amd64_<serial>.iso

trusty/ubuntu-14.04.6-desktop-amd64.iso
-> trusty / 14.04.6 / ubuntu / ubuntu_desktop_14.04.6_amd64_<serial>.iso

kubuntu/10.10/kubuntu-10.10-beta-desktop-amd64.iso
-> maverick / 10.10-beta / kubuntu / kubuntu_desktop_10.10-beta_amd64_<serial>.iso

ports/releases/gutsy/release/ubuntu-7.10-alternate-hppa.iso
-> gutsy / 7.10 / ubuntu / ubuntu_alternate_7.10_hppa_<serial>.iso
```

Legacy `ubuntu-core/releases/*` is deliberately excluded in the first pass.
Its historical field order does not match the current `coreName` projection, and
there are only about 90 files. Add it later with a dedicated rule if it is
wanted.

## Design

### 1. Source configuration

Replace the single `rsync_url`/`http_url` pair with an array of tables, keeping
the old keys as a compatibility mode:

```toml
[cdimage_sync]
work_dir    = "/var/tmp/cdimage-sync"
concurrency = 4
verify      = true

[[cdimage_sync.sources]]
name     = "cdimage"
layout   = "cdimage"
rsync_url = "rsync://cdimage.ubuntu.com/cdimage"
http_url  = "https://cdimage.ubuntu.com"

[[cdimage_sync.sources]]
name     = "releases"
layout   = "releases"
rsync_url = "rsync://cdimage.ubuntu.com/releases"
http_url  = "https://releases.ubuntu.com"

[[cdimage_sync.sources]]
name     = "old-releases"
layout   = "old-releases"
rsync_url = "rsync://cdimage.ubuntu.com/old-releases/releases/"
http_url  = "https://old-releases.ubuntu.com/releases"
```

Rules:

- `sources[].name` is required, unique, and safe as a directory name (used in
  logs, staging paths and `-source`); it should match `[A-Za-z0-9._-]+`.
- `sources[].layout` is required: `cdimage`, `releases` or `old-releases`.
- `sources[].rsync_url` and `sources[].http_url` are required; the HTTP base is
  the prefix that the source-relative listing paths are appended to.
- `sources` omitted or empty means the legacy single `cdimage` source built from
  the existing `rsync_url`/`http_url` fields. Keeping that fallback avoids
  breaking deployed configurations. If both `sources` and the legacy URL keys
  are set, treat that as a configuration error rather than guessing.
- Global `include`/`exclude` remain. Add optional per-source
  `include`/`exclude` for the debug/legacy cases that need them.
- New targets are not defaults; an existing config keeps syncing only
  `cdimage`.
- Add a `-source` flag (comma-separated names) to run a subset. This is
  essential for backfilling `old-releases` separately from routine runs.

### 2. Inventory and symlink resolution

`internal/synchronizer/cdimage/source.go`:

- Add source identity to `SourceFile` (for example `Source string`) and keep
  `LinkTo`.
- Run the listing with `-rl --list-only --no-motd` so `-l` reports
  `name -> target` for symlinks. Directory symlinks are still not followed by
  `rsync -r`.
- After parsing each source listing, resolve file symlinks to their final
  regular target:
  - target paths are relative to the link's directory; clean `..` components;
  - follow chains with a visited set and a hop limit;
  - the **source path stays the symlink path** (that is what HTTP and the
    virtual tree expose), but `Size` and `MTime` come from the resolved regular
    file;
  - drop directory symlinks;
  - a dangling file symlink becomes an `issue` and is skipped rather than
    aborting the run.
- Build a source-wide index of regular files before selection so `.pool` files
  can be used for size/mtime even though they are never selected as targets.
- Source-qualified keys: introduce a small key (`source name` + path, or a
  `fileRef` struct) and use it for `sizeByPath`, `serials`, `sumsSource` and
  the download cache.
- Stage downloads under `work_dir/downloads/<source>/<path>` so equal relative
  paths from different sources cannot collide.

Expected result for `releases`: the 144 symlinked artifact/companion paths are
treated like regular files. The one dangling 24.04.3 desktop ISO is reported and
skipped. For `old-releases`, the 2,022 file symlinks resolve; directory links
like `10.04 -> lucid` are skipped, so the archive is only walked once per real
codename directory.

### 3. Selection per source

Replace the global `Select`/`IsReleasedPath` with a source-aware selector. The
common rules stay: keep regular files and resolved file symlinks, keep
`SHA256SUMS`/`SHA256SUMS.gpg` as checksum sources, drop directories and
unresolved links.

Per layout:

- `cdimage`: keep the current released rules (including netboot tarballs, not
  expanded netboot).
- `releases`: accept exactly `<codename>/<file>`; this implicitly drops
  `include/`, `streams/`, `cdicons/`, `.pool/`, `.trace/`, `.vanilla/` and
  expanded `netboot/` trees. Unknown future codenames are accepted by design.
- `old-releases`: accept the shapes in the table above. Drop:
  - `.pool/`, `.trace/`, hidden paths;
  - `source/` subtrees;
  - `alpha-*`, `beta*`, `pre-alpha`, `pre-beta`, `snapshot*`, `netboot*`
    directories;
  - `mobile/`;
  - `ubuntu-core/releases/*` and legacy `ubuntu-server/<series>` in the first
    pass;
  - metadata/helper names: `.htaccess`, `HEADER.html`, `FOOTER.html`,
    `index.html`, `robots.txt`, `favicon.ico`, `CHECKSUMS`, `MD5SUMS*`,
    `SHA1SUMS*`, `SHA512SUMS*`, `wubi*.exe`, `*.iso.md5sum`.
    `SHA256SUMS*` must still be retained as a checksum source.
- Files that pass the shape filter but fail filename parsing are reported as
  issues and skipped, matching today's "one bad name does not hide the rest"
  behaviour.

### 4. Translation

`internal/synchronizer/cdimage/translate.go`:

- Keep `parseLegacyFilename` and `candidate` as the shared core.
- Add a classifier that picks the source grammar from `SourceFile.Source`
  (`cdimage`, `releases`, `old-releases`) and returns the normalised
  `sourcePath{product, dir, file}`.
- Apply the product normalisation above before `releaseCandidate`.
- Keep the existing series/codename learning. The archive gives `Learn` plenty
  of examples, including old codenames such as `trusty`, `breezy`, `warty`.
- `Plan` and `MTimeSerials` continue to operate on selected files.

### 5. Cross-source de-duplication and serials

Multiple sources and multiple old-releases path shapes genuinely name the same
artifact. The add-only gate hides this only at the very end, after duplicate
downloads/uploads; it should be resolved during planning.

- Deduplicate **primary artifacts by canonical identity** (the existing
  `candidate.identity()`) before serial assignment.
- Choose one representative deterministically:
  1. configured source order;
  2. a source directory that has `SHA256SUMS` (better validation);
  3. a regular file over a symlink;
  4. lexicographic path for a stable answer.
- Attach only the companions of the chosen representative. Do not select a
  companion whose primary was rejected.
- Deduplicate checksum targets and final `(container, object)` targets as a
  safety net. Log a warning when two different source paths produce the same
  canonical object.
- Run `MTimeSerials` after primary de-duplication so builds of the same identity
  from different mirrors do not get unrelated build counters.
- ISO units are keyed by the chosen source path, so each unique ISO is
  downloaded and serial-read once per run.

### 6. Download and staging

The HTTP fetcher stays. Source paths are appended to the per-source HTTP base;
symlink paths work because the HTTP servers follow them. Keep the existing
add-only gate and `swift upload` command.

Changes:

- `download(source string)` becomes source-aware and stages under
  `<source>/<path>`.
- `fetch` takes the source's `http_url`.
- Size validation uses the resolved-target size from inventory.
- If an HTTP fetch for a dangling symlink fails, report that source as an issue;
  do not try to guess a different path.
- Consider adding an `rsync -L` fetcher as a fallback option later. It is not
  needed for the current trees, but would make the sync usable against an HTTP
  host that blocks symlinked files.

### 7. Checksums and validation

- Keep folder-level checksum sources per selected source directory:
  `<dir>/SHA256SUMS` and `<dir>/SHA256SUMS.gpg`.
- Duplicate those bytes under every planned artifact in that directory exactly
  as today.
- Not only SHA256 validation is in scope. `old-releases` directories with only
  `MD5SUMS`/`SHA1SUMS` are mirrored as well with the same mechanism to add
  multiple `<artifact_name>.{md5,sha1}{,.gpg}`; size validation still applies.
- Do synthesize missing checksum files.

### 8. ISO serials

- Keep `.disk/info` as the authoritative source for ISOs.
- If `bsdtar` fails, `.disk/info` is missing, or the serial regex does not
  match, fall back to the precomputed mtime serial for that file and log a
  warning. Many historical images will take this path.
- Non-ISO artifacts keep the existing mtime serial with same-day build
  counters.
- This requires the fallback serial map to be built before the ISO pass, which
  it already is via `MTimeSerials`.

### 9. Architecture and filename support

Extend `internal/images`:

- add historic ports architectures to `baseArchitectures`: `armel`, `hppa`,
  `ia64`, `lpia`, `sparc`;
- keep `+variant` handling (`amd64+mac`, `powerpc+ps3`, `armhf+raspi2`,
  `riscv64+unmatched`, ...), which already works;
- add regression tests for old filenames such as
  `ubuntu-10.10-netbook-armel+dove.img`,
  `ubuntu-6.06.1-server-sparc.iso`, `ubuntu-9.04-mid-lpia.img`.

This changes canonical parsing globally but only widens what is accepted; it
does not affect existing artifact names.

### 10. VFS projection and verification

The sync currently verifies every source path through `vfs.LayoutCDImage`. With
three source grammars that is no longer sufficient.

Required for the new `releases` source:

- `LayoutReleases` must project canonical `ubuntu-server` and `ubuntu-wsl`
  products with `releasedName(obj)` under `<version>/` and `<codename>/`.
  Today it only handles `product == "ubuntu"`, so every server/WSL object from
  `releases.ubuntu.com` would be uploaded but not servable or verifiable.
- Folder-level `SHA256SUMS`/`SHA256SUMS.gpg` aliases must also be synthesised
  in `LayoutReleases`; today `addChecksumAliases` only runs for
  `LayoutCDImage`. Update the existing test that asserts the releases layout
  has no synthetic checksums.

Recommended for `old-releases`:

- add a `vfs.LayoutOldReleases` (`old-releases`) and expose it through the same
  layout registry, rsync modules and `[layouts]` host table;
- project the flat official tree (`<version>/<name>` and `<codename>/<name>`)
  for `ubuntu`/`ubuntu-server`/`ubuntu-wsl`;
- project the historical flavour shapes as aliases
  (`<product>/releases/<series>/release/<name>`,
  `<product>/<series>/release/<name>`, `<product>/<series>/<name>`,
  `<product>/ports/releases/<series>/release/<name>`);
- project the nested `releases/...` and `ports/releases/...` official shapes;
- reuse `addChecksumAliases` for this layout;
- include point-release directory names (`14.04.6`) where the source tree has
  top-level symlinks for them.

Without this layout, `old-releases` objects are still ingested and visible
through the canonical `images` layout, but the legacy archive tree cannot be
served faithfully and source-path verification is incomplete. Treat the layout
as part of "support", even if it lands in a second commit.

Verification should select the view by the target's source layout
(`cdimage` -> `LayoutCDImage`, `releases` -> `LayoutReleases`,
`old-releases` -> `LayoutOldReleases`) and keep the existing checksum-alias
checks. Also make `folderChecksumPath` layout-aware rather than assuming the
cdimage `ubuntu-core/.../current` alias.

### 11. CLI, results and logs

- Add `-source` selection.
- Add `Source` to `Result` and to the human-readable summary; include per-source
  listed/selected/target/uploaded counts.
- Inventory, downloads and uploads log the source name.
- `-limit` and `-filter` continue to apply after per-source selection; they
  apply globally, not just to each selected source.
- Dry-run remains download-free and reports the same de-duplicated plan as a
  real run.

## Files to change

| File | Change |
| --- | --- |
| `internal/config/config.go` | `sources` array, per-source defaults/validation, legacy fallback, `old-releases` layout name |
| `internal/synchronizer/cdimage/sync.go` | multi-source config, source-aware inventory/download/verify, dedup, result source, ISO fallback |
| `internal/synchronizer/cdimage/source.go` | source-aware parsing/selection, `-l`, symlink resolution, metadata filter, source identity |
| `internal/synchronizer/cdimage/translate.go` | classifiers for `releases` and `old-releases`, product normalisation, target source/layout |
| `internal/synchronizer/cdimage/plan.go` | de-duplication before serial assignment, source-scoped checksum keys |
| `cmd/cdimage-sync/main.go` | pass sources, `-source`, summary output |
| `internal/images/images.go` | historic ports architectures |
| `internal/vfs/layout.go` | releases server/WSL projection, checksum aliases, optional `old-releases` layout |
| `internal/vfs/catalog.go` / tests | layout registry and projection tests |
| `README.md`, `config.example.toml`, `config-synchronizer.toml` | document sources and backfill procedure |

## Testing

Unit tests:

- classifier table with every source shape above, including server/WSL,
  milestone versions, old architectures and duplicate shapes;
- listing with regular files, file symlinks, symlink chains, directory
  symlinks and a dangling link;
- selection exclusions: `.pool`, `source`, `alpha-*`/`beta*`, `netboot*`,
  `snapshot*`, `mobile`, metadata and `MD5SUMS`/`SHA1SUMS` versus retained
  `SHA256SUMS`;
- source-qualified downloads and staging paths;
- de-duplication across sources/shapes, including companion selection and
  checksum selection;
- ISO serial fallback when `.disk/info` is missing or malformed;
- new architecture parsing;
- config: legacy fallback, explicit sources, duplicate names, unknown layouts,
  invalid URLs.

Integration tests:

- two fake sources served by separate `httptest` servers plus a fake rsync
  listing, exercising source-qualified paths;
- same canonical object produced by two sources -> one download, one upload;
- `releases` server/WSL object verifies through `LayoutReleases`;
- synthetic `SHA256SUMS` in the releases layout;
- old-releases flat/product/ports paths verify through the old layout (or, if
  the layout is deferred, are explicitly marked as index-only verification);
- add-only re-run uploads nothing;
- dry-run performs no downloads and no uploads.

Real-data smoke tests (manual):

```sh
./cdimage-sync -config config.toml -source releases -dry-run -json > /tmp/releases.json
./cdimage-sync -config config.toml -source releases -limit 3
./cdimage-sync -config config.toml -source old-releases -limit 3
```

## Rollout and runbook

1. Ship the multi-source code without the legacy single-source fallback. Existing
   deployments will be adapted, do not try to keep things backward compatible.
2. Configure and run `releases` first: 192 artifact/companion paths, one
   dangling link, and mostly small metadata plus a handful of multi-GB ISOs.
3. Backfill `old-releases` separately with `-source old-releases`. It is a
   multi-TB archive: thousands of images, with ISO serials requiring a full
   download under the current design. Add-only makes interruption and rerun
   safe; `-limit`/`-source` make it inspectable.
4. Once the old layout lands, map `old-releases.ubuntu.com` in `[layouts]` and
   add an `old-releases` rsync module if the archive is to be served.
5. Re-run without `-source` to keep all configured trees current.

## Risks and open questions

- **Serving scope.** Importing `old-releases` is useful through the canonical
  `images` layout even without a legacy layout, but faithful archive serving and
  full round-trip verification need `vfs.LayoutOldReleases`. It will be done in
  a second commit.
- **Volume.** `old-releases` is thousands of images and many TB. A full first
  run is a deliberate backfill, not a routine sync. A later optimisation could
  read `.disk/info` with HTTP range requests instead of downloading whole ISOs.
  That optimization will be done in a third commit.
- **Checksum coverage.** All checksums are handled. Older series will have no
  per-artifact sha256 checksum object but will have per-artifact .md5 or .sha1.
  Adding MD5/SHA1 aliases requires new canonical suffixes and VFS aliases.
- **Historic architectures.** Adding `armel`, `hppa`, `ia64`, `lpia`, `sparc`
  widens the canonical grammar globally. This is safe for existing names but
  should be reviewed as a public model change.
- **Mtime serials are mirror metadata.** Old non-ISO images get a serial from
  the archive copy time. Add-only means a change in that mtime creates a new
  canonical object rather than replacing it. The representative-path rule keeps
  the choice deterministic across duplicate shapes, but source mirror rewrites
  can still introduce churn.
- **Source availability.** The `releases` snapshot currently contains one
  dangling symlink. The importer must report and skip that rather than fail the
  whole run.
- **Legacy exclusions.** `ubuntu-core/releases/*`, `mobile/*`, `source/*` and
  pre-release directories are intentionally not imported in the first pass.
  Confirm whether any of them are wanted; each needs its own naming rule.

## Suggested milestones

1. **Config and source model.** `sources` table, no legacy fallback, `-source`,
   per-source validation. Breaking change for existing configs.
2. **Inventory.** `-l`, symlink resolution, source-scoped keys, per-source
   selection and metadata filtering.
3. **Translation and planning.** New classifiers, product normalisation,
   architecture allowlist, de-duplication, serial fallback, ISO fallback.
4. **VFS contract.** Releases server/WSL projection and checksum aliases;
   `old-releases` layout is in scope as well, in the second commit.
5. **Verification and documentation.** Layout-aware verification, config
   examples, README, runbook, real-data smoke tests.
