# Installation

Toise ships as a single Apache-2.0 Go binary with **no external runtime
dependencies** — no cluster, no orchestrator, no database to provision. The
storage engine ([Pebble](https://github.com/cockroachdb/pebble)) is embedded.

Choose whichever fits: the **install script** (recommended), a **prebuilt
archive**, the **Docker image**, or **build from source**. Building from source
is the path for contributors.

## Install script (recommended)

The script resolves the latest release, downloads the archive for your platform,
verifies its sha256, and copies `toise-server` and `toise-probe` into a
directory. It does nothing else.

```bash
curl -fsSL https://toise.dev/install.sh | sh
```

It installs into `~/.local/bin` by default and prints a note if that directory is
not on your `PATH`. Two options:

```bash
curl -fsSL https://toise.dev/install.sh | sh -s -- --version <tag> --dir <path>
```

- `--version <tag>` installs a specific release (for example `v0.32.0`) instead
  of the latest.
- `--dir <path>` sets the install directory. For a system-wide install, use
  `sudo sh -s -- --dir /usr/local/bin`.

Check the result:

```bash
toise-server --version     # version (commit)
```

`--version` answers without starting anything, which matters when the file on
disk has been renamed. The running server also prints its version on the first
line of stdout and publishes it as `toise_build_info{version,commit}` on
`/metrics`, but both need it started first.

## Prebuilt archive

Every release attaches static, dependency-free archives to the
[GitHub Releases page](https://github.com/toise-dev/toise/releases), one per
platform with a `.sha256` sidecar, named `toise_<version>_<os>_<arch>.tar.gz`
(`os` is `linux` or `darwin`; `arch` is `amd64` or `arm64`).

Download the one for your platform, verify it, and extract. `VERSION` below is
resolved to the latest release tag. To install another release, set it yourself
to a tag from the releases page (for example `VERSION=v0.32.0`, an example only).

```bash
VERSION=$(curl -fsSLI -o /dev/null -w '%{url_effective}' \
  https://github.com/toise-dev/toise/releases/latest | sed 's|.*/||')
OSARCH=linux_amd64      # or linux_arm64, darwin_amd64, darwin_arm64
BASE=toise_${VERSION}_${OSARCH}.tar.gz

curl -fsSLO https://github.com/toise-dev/toise/releases/download/${VERSION}/${BASE}
curl -fsSLO https://github.com/toise-dev/toise/releases/download/${VERSION}/${BASE}.sha256
sha256sum -c ${BASE}.sha256    # on macOS: shasum -a 256 -c ${BASE}.sha256
tar -xzf ${BASE}
```

!!! note "Releases up to v0.26.1"
    In these releases the `.sha256` file separates hash and name with a single
    space, which `shasum -c` on macOS refuses. Compare the hash by hand there
    (`shasum -a 256 ${BASE}` against the file's first field).

Each archive contains `toise-server` and `toise-probe` (plus README, LICENSE, and
CHANGELOG). Copy both to a directory on your `PATH`, for example:

```bash
install -m 755 toise_${VERSION}_${OSARCH}/toise-server toise_${VERSION}_${OSARCH}/toise-probe ~/.local/bin/
toise-server --version
```

## Docker image

A distroless (static, nonroot) image is published to GHCR on every release,
tagged with the version and `latest`:

```bash
docker run --rm \
  -p 8080:8080 -p 4317:4317 \
  -v toise-data:/data \
  ghcr.io/toise-dev/toise:latest
```

To pin a release, replace `latest` with its tag from the releases page (for
example `:v0.32.0`, an example only).

The container serves the HTTP surface (GraphQL/MCP/debug UI) on `8080` and OTLP/gRPC
on `4317`, and keeps its event log in the `/data` volume. It runs `toise-server`
with no authentication by default — front it with TLS and a bearer token for any
exposed deployment (see [Authentication & TLS](configuration.md#authentication-tls)).

## Prerequisites (build from source)

- **Go 1.27.4 or newer** ([go.dev/dl](https://go.dev/dl/)). `go.mod` requires 1.27.4, so the toolchain is acquired automatically.
- `make` and `git`.
- A POSIX shell (Linux or macOS). Windows builds are produced in CI.

## Build from source

```bash
git clone https://github.com/toise-dev/toise.git
cd toise
make build
```

`make build` produces three binaries in `bin/`:

| Binary | What it is |
| --- | --- |
| `toise-server` | the backend — OTLP ingestion + GraphQL + MCP + debug UI |
| `toise-demo` | seeds a self-contained demo dataset (no producer needed) |
| `toise-probe` | a real OTLP/gRPC producer for live, end-to-end testing |

!!! note "Use `make`, not raw `go build`"
    The Makefile injects version metadata via `-ldflags` and sets the build
    environment. Prefer `make build` over calling `go build` directly.

### Try the bundled demo

`toise-demo` seeds a "day in the life of `web-server-1`" dataset, so you do not
need a producer yet. It is built by `make build` but is **not** in the release
archives, so this path needs a source build:

```bash
./bin/toise-demo   --data-dir ./demo-data     # seed the demo event log
./bin/toise-server --data-dir ./demo-data     # serve it
```

Then open **<http://127.0.0.1:8080/>** for the debug UI, or the GraphQL
playground at **<http://127.0.0.1:8080/playground>**.

### Alternative: `go install`

To install just the server into your `GOBIN`:

```bash
go install github.com/toise-dev/toise/cmd/toise-server@latest
```

This skips the version-stamping that `make build` performs, but is convenient
for a quick try.

## Run it

With `toise-server` and `toise-probe` on your `PATH` (from the install script or an archive),
the quickest way to see something is a live run over the real OTLP path. After a
source build, run the same commands from `bin/`.

### A live run over the real OTLP path

To exercise the real ingestion path, run a fresh server and point one or more
`toise-probe` agents at it — a real OTLP/gRPC producer that heartbeats an
evolving topology (process restarts, an interface flap, multi-agent reference
counting):

```bash
toise-server --data-dir ./live-data &
toise-probe --producer agent-a            # in another terminal
toise-probe --producer agent-b            # a second agent sharing a host/db
```

Or simulate a larger fabric in one process:

```bash
toise-probe --hosts 60 --interval 60s --heartbeat 6s   # a 60-machine fleet
```

## Default endpoints

| Path | Surface |
| --- | --- |
| `http://127.0.0.1:8080/` | Debug UI (operators) |
| `http://127.0.0.1:8080/graphql` | GraphQL API (and WebSocket subscriptions) |
| `http://127.0.0.1:8080/playground` | Interactive GraphQL playground |
| `http://127.0.0.1:8080/mcp` | MCP server (Streamable HTTP) |
| `127.0.0.1:4317` | OTLP/gRPC ingestion |

All listeners bind to **loopback by default**. Exposing them to other hosts is
an explicit choice — see [Configuration](configuration.md).

!!! warning "No authentication by default"
    Out of the box Toise has no authentication — keep it on loopback or a trusted,
    network-isolated segment. For an exposed deployment, enable bearer-token auth
    and TLS and run with `--production`. See
    [Authentication & TLS](configuration.md#authentication-tls).

## Next steps

- [Configure toise-server](configuration.md) — listeners, storage, retention.
- [Ingest OTLP entity events](ingestion.md) from your producers.
- [Query the graph](querying/index.md) via GraphQL, MCP, or the debug UI.
