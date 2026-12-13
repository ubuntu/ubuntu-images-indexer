# ubimi - Ubuntu Image Indexer

This is a simple `go` program that keeps and serves an in-memory index of an
S3-compatible object store (for example RadosGW). This is essentially a
replacement for Apache's autoindex feature, against a more modern Object
Storage. All storage access goes through `rclone`.

## Architecture

Over HTTP, this program is not intended to serve the bytes stored on that
object storage, but rather simply points to them. An optional rsync listener,
served on a separate port, instead streams the object bytes for mirroring.
Intended deployement is as follow:
```
                  http clients
                       |
                       V
        +----------> HAProxy ------------------+
        |                                      |
frontend filtering /images/              default frontend
   serves bytes (http)                         |
        |                                      |
        V      +<----- indexes --------<+      V
    RadosGW <--|                        |--> ubimi <---- rsync clients
               +>-serves bytes (rsync)->+               (rsync://:873)
```

ubimi indexes RadosGW over the S3 API using rclone; HTTP clients are then
redirected straight to RadosGW, while rsync clients (on a separate listener) are
served the object bytes through ubimi.

The architecture of ubimi keeps the object-store calls abstracted behind a
generic "storage" interface, implemented with rclone, so ubimi and cdimage-sync
share one storage tool. Every rclone invocation is bounded by a timeout and
retried with exponential backoff; an interrupted object stream resumes from
the byte offset it reached. The HTTP and rsync listeners both render the
canonical images tree through a `vfs.Layout`, which projects the legacy
`cdimage.ubuntu.com`, `releases.ubuntu.com` and `old-releases.ubuntu.com` trees
out of it, so the same semantic model serves both the old and the current
layouts.

## Local development

Instead of running a separate object-store service, use rclone's built-in S3
server as a throw-away local store:

```sh
mkdir -p /var/tmp/ubimi-s3
rclone serve s3 --addr 127.0.0.1:8080 \
  --auth-key test:tester,testing \
  /var/tmp/ubimi-s3
```

Point the configuration at it with `provider = "Rclone"`, endpoint
`http://127.0.0.1:8080/`, access key `test:tester` and secret `testing`.
`config.toml` and `config-synchronizer.toml` are already set up this way.
Populate the store with [`scripts/seed-s3.sh`](scripts/seed-s3.sh).

## Building and running

```sh
go build ./cmd/ubimi
./ubimi -config config.toml
```

Building requires a C toolchain (cgo), because the rsync support pulls in the
`gokrazy/rsync` dependency chain (see below). Running requires `rclone` in
`PATH`.

## Importing cdimage and release trees

`cmd/cdimage-sync` is a separate one-shot importer for released Ubuntu artifacts.
It inventories every configured upstream tree with `rsync`, resolves file
symlinks to their real targets, downloads changed or missing files over HTTP,
translates them into the canonical `{release}/{product}/{artifact}` layout,
reads ISO serials from `.disk/info` with `bsdtar`, and uploads the canonical
objects with `rclone` over the S3 API. Large images are sent as native S3
multipart uploads instead of separate segment objects. ubimi itself stays
read-only and continues to serve the canonical tree through its layouts.

Artifact names carry no build ID: the canonical name is
`{release}/{product}/{project}[_{subproject}]_{version}_{arch}{ext}`, and the
build ID is recorded in the generated metadata companion. The sync is add-only:
it never deletes or updates an existing canonical object. A second run is
therefore idempotent, and once a canonical identity exists the first build
written for it is kept until the store is cleaned.

Artifacts are staged in `work_dir` only while they are in flight: each source is
downloaded, uploaded, and removed from the staging directory, with at most
`concurrency` files staged at once. ISO serials are read from the staged ISO
immediately before its upload, so the work directory does not need room for the
whole source tree. Historical ISOs without a usable `.disk/info` fall back to
their modification-time serial.

HTTP downloads are retried with backoff like external commands. An attempt that
stops receiving data is abandoned and retried, so a mirror that accepts a
connection but never responds cannot stall the whole run.

```sh
# Prerequisites: rsync, bsdtar (libarchive-tools) and rclone.
go build ./cmd/cdimage-sync
./cdimage-sync -config config-synchronizer.toml -dry-run
./cdimage-sync -config config-synchronizer.toml
```

cdimage-sync has its own configuration file, independent from ubimi's. Its
`[s3]` section drives rclone for both the read-only verification index and the
uploads, through `RCLONE_S3_*` environment variables. Each upstream tree is a
`[[sources]]` table; `name` is required and unique, and `layout` selects the
source path grammar. The former `[cdimage_sync]` section, its reused
credentials, the removed Swift `[storage]` section and the top-level
`rsync_url`/`http_url` keys are no longer accepted; move each source into its
own `[[sources]]` table:

```toml
work_dir    = "/var/tmp/cdimage-sync"
concurrency = 4
dry_run     = false
verify      = true
bsdtar      = "bsdtar"
rclone      = "rclone"
rsync       = "rsync"

# S3 credentials and multipart tuning for rclone.
[s3]
provider          = "Ceph"
endpoint          = "https://radosgw.example.com:443/"
access_key_id     = "access"
secret_access_key = "secret"
# Files above upload_cutoff are uploaded as multipart parts of chunk_size.
upload_cutoff      = "1G"
chunk_size         = "64M"
upload_concurrency = 4

[[sources]]
name      = "cdimage"
layout    = "cdimage"
rsync_url = "rsync://cdimage.ubuntu.com/cdimage"
http_url  = "https://cdimage.ubuntu.com"

[[sources]]
name      = "releases"
layout    = "releases"
rsync_url = "rsync://cdimage.ubuntu.com/releases"
http_url  = "https://releases.ubuntu.com"

[[sources]]
name      = "old-releases"
layout    = "old-releases"
rsync_url = "rsync://cdimage.ubuntu.com/old-releases/releases/"
http_url  = "https://old-releases.ubuntu.com/releases"
```

The `[s3]` values map directly onto rclone's on-the-fly S3 backend environment:
`RCLONE_S3_PROVIDER`, `RCLONE_S3_ACCESS_KEY_ID`, `RCLONE_S3_ENDPOINT` and
`RCLONE_S3_SECRET_ACCESS_KEY`, plus the optional multipart variables. The same
environment can be used to check access before a sync:

```sh
RCLONE_S3_PROVIDER=Ceph \
RCLONE_S3_ACCESS_KEY_ID=access \
RCLONE_S3_ENDPOINT=https://radosgw.example.com:443/ \
RCLONE_S3_SECRET_ACCESS_KEY=secret \
rclone ls :s3:
```

New targets are not defaults: a configuration keeps syncing exactly the sources
it lists. Global `include`/`exclude` globs apply to every source, and the same
keys inside a source table narrow that source.

`old-releases` is a multi-TB historical archive. Configure it, but backfill it
separately so routine runs stay small:

```sh
# Inspect the plan first, then import a small sample.
./cdimage-sync -config config-synchronizer.toml -source old-releases -dry-run -json > /tmp/old-releases.json
./cdimage-sync -config config-synchronizer.toml -source old-releases -limit 3

# Import releases.ubuntu.com on its own.
./cdimage-sync -config config-synchronizer.toml -source releases

# Keep every configured tree current.
./cdimage-sync -config config-synchronizer.toml
```

Every image artifact is mirrored with a generated
`<image_full_name_with_extension>.metadata.json` companion next to it. The
file records the image name, project, optional subproject, build ID, build date
(the source's last-modified time), series, full architecture, version and tags.
The tags say whether the image is `canonical` or `community`, and whether it is
`supported`, a `concept`, `beta` or `snapshot`. A series past its date in
`/usr/share/distro-info/ubuntu.csv` additionally gets `end-of-life`, without
replacing the other tags. Like every other canonical object it is added once
and never updated or deleted.

Useful flags:

- `-source` limits the run to a comma-separated subset of configured sources;
- `-dry-run` prints the target plan without downloading or uploading (ISO
  serials in this mode are the best-effort mtime values);
- `-json` emits a machine-readable plan/summary, including per-source counts;
- `-verify`/`-verify=false` overrides post-upload vfs verification;
- `-limit` and `-filter` narrow a debugging run and apply globally, after
  per-source selection.

Exit status is `0` when every target already existed or was uploaded and
verified, `1` when one or more targets failed or the run was interrupted, and
`2` for configuration or usage errors. Targets left unprocessed by an
interruption are reported as `aborted`, not `failed`.

## rsync listener

ubimi can optionally also speak the rsync daemon protocol
(backed by [`gokrazy/rsync`](https://github.com/gokrazy/rsync)). The object store
holds the canonical images tree as `{release}/{product}/{path}` object names,
spread across containers (one per series, named after the series codename). The
rsync listener exposes that tree through one module per legacy layout:

- `cdimage` presents the old `cdimage.ubuntu.com` tree, projecting a canonical
  object onto paths such as `ubuntu/releases/noble/release/...`. Every directory
  that serves images also exposes `SHA256SUMS` and `SHA256SUMS.gpg`, aliasing
  the first per-artifact checksum served there, as the old tree did;
- `releases` presents the old `releases.ubuntu.com` tree, projecting onto paths
  such as `24.04/ubuntu-...iso`, including server and WSL images, and the same
  folder-level checksum aliases;
- `old-releases` presents the historical `old-releases.ubuntu.com/releases`
  archive, including the flat official tree, the nested `releases/...` and
  `ports/releases/...` trees, and the flavour product shapes;
- `images` exposes the canonical tree unchanged, but keeps each object's
  per-series container as the first path segment
  (`noble/24.04/ubuntu/...`).

The rsync modules partition images by lifecycle state: `old-releases` serves
only images tagged `end-of-life`, while every other module serves only supported
images. An image's companions follow it, and folders left empty by this
filtering are hidden. An image without a metadata companion is considered
supported.

The legacy layouts are projections of the parsed canonical tree rather than
string rewrites: the release series names the directory (its version, and the
container's codename wherever the legacy tree keeps both), while artifact names
are rebuilt in the historical hyphen-separated form from their parsed project,
optional subproject, version, architecture and extension. The semantic model
(`internal/images`) discovers series, codenames, products, point releases and
artifact fields from the tree itself — computed once per index snapshot and
shared by every layout — and `internal/vfs` projects it onto each layout through
a single `fs.FS` engine, so nothing about a particular series is configured or
hard-coded.

```sh
# in config.toml
[rsync]
listen = ":873"
modules = ["cdimage", "releases", "images"]

rsync rsync://localhost:873/cdimage/ubuntu/releases/noble/release/...
rsync rsync://localhost:873/releases/24.04/
rsync rsync://localhost:873/images/noble/24.04/ubuntu/
```

Module names other than these expose all containers directly. Unlike the
HTTP listener — which redirects clients
to the object store — the rsync daemon has no redirect mechanism, so file
transfers are streamed from the object store on demand. The `[rsync]` section is
inert unless `listen` is set.

`gokrazy/rsync` is vendored under `vendor/` with a local patch to
`internal/sender/flist.go`: upstream does not list a non-recursively requested
directory's immediate entries, so `rsync --list-only` only emitted `.`. The
patch restores the one-level listing that stock rsync daemons produce. It is
kept in [`scripts/gokrazy-rsync-list-only.patch`](scripts/gokrazy-rsync-list-only.patch)
so it can be re-applied after a dependency refresh with `make vendor`, and the
`internal/vfs` rsync test guards it: re-running `go mod vendor` alone will
discard the patch, which that test detects.

## Configuration

See [`config.example.toml`](config.example.toml) for a full ubimi example and
[`config-synchronizer.toml`](config-synchronizer.toml) for the separate
cdimage-sync configuration. The two binaries never share a configuration file.
Unknown keys are rejected at load time, so a stale or misspelled section fails
fast rather than being ignored. ubimi talks to the S3 API through rclone using
the credentials in `[storage]`, enumerates every bucket in the account, and
crawls them into an in-memory index. Listing links and redirects are built from
the required `storage.public_url` so that clients always reach the object store
directly; ubimi never proxies object bytes.

Requests are served through one of the `vfs` tree layouts, selected per request
hostname by the `[layouts]` table. The `images` layout is the canonical tree
whose first path segment selects the container and whose remainder is the object
prefix, mirroring the object-store path layout (`{public_url}/{container}/{object}`).
The `cdimage` and `releases` layouts present the legacy `cdimage.ubuntu.com` and
`releases.ubuntu.com` trees, projected from the canonical objects. Hosts not
listed fall back to the `images` layout:

```toml
[layouts]
"cdimage.ubuntu.com"  = "cdimage"
"releases.ubuntu.com" = "releases"
```

An indexed object is served with a redirect to the object store; directories are
rendered as listings. This replaces the earlier host+URI redirect farm, so the
same layout logic drives both the HTTP and rsync listeners.

### Searching images

`/search` lists images as a flat table instead of a directory tree. Each row
links straight to the image in the object store and back to the folder it came
from, where companion files such as checksums, signatures and manifests are
available. With no parameters it lists every image exposed by the selected
layout; query parameters narrow the result:

```sh
/search?q=desktop                 # free text over paths and parsed fields
/search?release=noble             # release version, series or container
/search?product=kubuntu           # product or flavour
/search?arch=arm64                # architecture
/search?version=24.04.3           # artifact version
/search?ext=.iso                  # artifact extension
```

`release`, `series`, `container`, `codename`, `product`, `project`,
`subproject`, `arch`, `architecture`, `version`, `ext`, `name` and `folder` are
understood as exact, case-insensitive filters; repeated or comma-separated
values are alternatives. Filters combine with each other and with free text.

### Latest permalinks

The canonical layout exposes a virtual `latest` folder in every series
container, `{container}/latest`. It is reported as a symlink (so rsync sees a
real link to the series' newest release version, e.g. `noble/latest -> 24.04.5`,
and preserves it with `-l`), but its contents are materialised per product. That
way products that lag the series' newest overall release still have a working
latest path.

Inside `latest`, every artifact also appears under a codename-based name with
the point release removed: for example,
`kubuntu_desktop_24.04.5_amd64.iso` is also available as
`kubuntu_desktop_noble_amd64.iso`. These aliases exist only in the virtual
latest folder, never in the real version directories. That gives a stable path
to the newest image:
`noble/latest/kubuntu/kubuntu_desktop_noble_amd64.iso`.

## Testing

```sh
go test ./...
```

## Packaging

The Go application is shipped as a machine charm. The charm builds both
`ubimi` and `cdimage-sync` with cgo enabled, so a C toolchain is required; it is
installed inside the charm's build environment.

```sh
charmcraft pack     # builds ubuntu-images-indexer_amd64.charm
```

The `rockcraft.yaml` file is still available if a standalone OCI image is
wanted, but it is not used by the machine charm.

### Deploying with Juju

```sh
juju deploy ./ubuntu-images-indexer_amd64.charm
```

The charm takes each binary's complete configuration as its own option and
writes it verbatim: ubimi's to `/etc/ubimi/config.toml`, cdimage-sync's to
`/etc/ubimi/cdimage-sync.toml`:

```sh
juju config ubuntu-images-indexer config="$(cat config.toml)"
juju config ubuntu-images-indexer cdimage-sync-config="$(cat config-synchronizer.toml)"
```

Each provided binary has its own boolean, its own configuration option and its
own systemd unit. ubimi is enabled by default; cdimage-sync is disabled by
default because it is a one-shot importer:

```sh
juju config ubuntu-images-indexer enable-ubimi=true
juju config ubuntu-images-indexer enable-cdimage-sync=false
```

The units are `ubimi.service` and `cdimage-sync.service` under
`/etc/systemd/system`. The per-host `[layouts]` table is part of the ubimi
configuration, so it is fully available through the charm.

#### Refreshing the `CHARMHUB_TOKEN`

The `CHARMHUB_TOKEN` is what allows the CI to push the charm to charmhub. If it expires, you can refresh it with the following:
```
charmcraft login --export=secrets.auth --charm=ubuntu-images-indexer  --permission=package-manage --permission=package-view --ttl=$((3600*24*365))
cat secrets.auth
```
