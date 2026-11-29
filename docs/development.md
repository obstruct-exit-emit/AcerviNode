# Development

Go 1.25+ backend, React 19 + Vite frontend (Node 22+) — matching LibriNode's own
stack exactly, embedded into the same binary via `go:embed`.

```sh
cd web && npm ci && npm run build && cd ..        # frontend — only needed after UI changes
go run ./cmd/acervinode                            # starts on http://localhost:7846
go vet ./...
go test ./internal/... ./cmd/... -timeout 600s
go build ./cmd/acervinode                          # embeds web/dist if present
```

Always give `go test` its `-timeout 600s`, and don't wrap the run in an outer
`timeout`: that has produced a falsely green report. The full check before a
commit is the frontend suites plus `tsc -b` and `npm run lint` in `web/`, then
`go build ./...`, `go vet ./...` and the Go tests.

A committed `web/dist/.gitkeep` keeps `go build` working on a fresh clone even
before `npm run build` has ever run — you'll just get an empty `/` until it has.
That cuts the other way too, though: `go build` on its own never checks
whether `web/dist` is *current*, just that something's there — see
[Installation](installation.md#updating-an-existing-from-source-install) for
why that matters and reach for `make build` instead of a bare `go build`
whenever you actually want a real binary to run or deploy (not just the
`go run` loop above, which serves the frontend from `web/dist` the same way
either way).

### How the frontend is served, and why a deploy reaches the browser

`web.Handler` serves the embedded `dist/` with two different caching rules,
and the split is what makes a deploy actually arrive:

- **`index.html` and client-side routes**: `Cache-Control: no-cache`. It is
  the only file whose contents change at a fixed URL, and it is what points
  at the current fingerprinted bundle. `no-cache` still allows a conditional
  request, so an unchanged index costs a 304 rather than a full download.
- **`assets/*`**: `max-age=31536000, immutable`. Vite changes their name
  whenever their contents change, so a cached copy can never be wrong — and
  without this every navigation re-downloads the whole bundle.

A missing asset is a `404`, not the SPA fallback. Answering
`/assets/index-OLDHASH.js` with `index.html` hands the browser HTML under a
JavaScript name: it fails on a MIME mismatch rather than saying the file is
gone, which is the wrong answer for a stale page and hides the one signal
telling a client its index is out of date. Paths without a file extension
still fall back to the app, so deep links and hard refreshes work.

This was found the hard way: served with no cache headers at all, browsers
applied heuristic caching to `index.html`, and a deployed UI change stayed
invisible in the browser while being demonstrably live on the server.

Frontend tests (vitest, no browser needed):

```sh
cd web && npm test
```

Four suites, all against `src/detect.ts` — the add form's type detection,
encoding unwrapping, decode state machine and batch sanitizing:

| File | What it is for |
| --- | --- |
| `detect.test.ts` | Example-based. Cases someone thought of. |
| `detect.property.test.ts` | Fifteen invariants over thousands of generated inputs. Found two idempotence bugs nothing hand-written would have. |
| `detect.boundary.test.ts` | Every hard limit at the value and one either side. |
| `detect.adversarial.test.ts` | Input built to exploit specific decisions rather than to represent anything real. |

The property suite runs 4,000 inputs per invariant in CI, which keeps it
under a second. For a deep hunt raise `N` and lift vitest's per-test
timeout, which 40,000 comfortably exceeds:

```sh
npx vitest run detect.property --testTimeout=180000
```

Two warnings from experience. A fuzzer is only as trustworthy as its
generators — the first two failures it produced were both bugs in the
harness (splitting a character set with `split('')` tore an astral
character into lone surrogates; building base64 with
`String.fromCharCode(...bytes)` overflows the stack once nesting reaches
megabytes), and both read exactly like product bugs. Check the generator
before the code. And every fix here is mutation-checked: revert the fix
alone and confirm a test fails, because a test that passes either way is
not protecting anything. That logic
decides which endpoint an add goes to from a pasted link or an uploaded
file's bytes, has genuinely fiddly edges — an extension in a query string, a
half-typed URL, XML that isn't an NZB — and is the kind of pure function unit
tests are actually good at. CI runs it alongside the Go suite.

`stepDecode`/`undoDecode` are pure for a specific reason. Decoding rewrites
the input field, which re-runs the effect that did the rewrite, so the
behaviour only makes sense across that second pass — and two bugs hid in
exactly that gap while the logic lived in component state. The tests drive
the pair to a fixed point the way React does, which is why they catch what
inspection did not. Prefer that shape over adding a DOM test setup: there is
no jsdom here, and this stayed testable without one.

Batch support is built the same way. `sanitizeBatch`/`detectField` are pure, so
the tricky half — pulling links out of arbitrary prose, decoding each to its
own depth, expanding a blob that decodes to a list — is covered before any UI
exists. Two rules there are load-bearing enough to be worth mutation-checking
when touched: `isRecognisable` requires a single token (without it a decoded
list beginning with a magnet is swallowed whole as one enormous link), and
`decodeOnce` rejects control characters (which is what stops a bare infohash,
itself valid base64, from being decoded into binary noise).

Frontend-only iteration (Node 22+):

```sh
cd web
npm install
npm run dev      # Vite dev server on its own port, proxies /api to :7846
npm run build    # production build into web/dist, embedded on the next go build
```

> **Run the tests on Linux** (WSL works). Some assume Linux path separators and
> file permissions and fail on Windows, and Windows Smart App Control can block
> the unsigned test programs Go builds. From WSL, copy the tree into the Linux
> filesystem first: permissions under `/mnt/c` do not behave like Linux.
>
> **Windows note:** the source can live on Windows, but build, test and run it
> in WSL. The backend is plain Go and cross-compiles for Windows, and nothing in
> it needs FUSE or a mount — but nothing is tested there either: CI and every
> live test run on Linux, and production deployment targets Linux (same posture
> as LibriNode).

## Layout

```
cmd/acervinode/         entrypoint: config, database, provider registry, HTTP servers, importer
internal/config/         config.yaml + env overrides, defaults/validation
internal/database/        SQLite open + embedded migrations, downloads CRUD
internal/debrid/           provider interfaces (Torrent/Usenet/WebDownload/
                            Account/TorrentInfo), the Registry, shared types
    torbox/                  TorBox client + all three provider adapters
    alldebrid/               AllDebrid client + torrent and web-download adapters
    premiumize/              Premiumize client + all three provider adapters
internal/mega/            reads a public Mega folder's layout, for folder imports
internal/torrentfile/     reads a .torrent's infohash and own name out of the file itself
internal/backup/          scheduled snapshots: the database (VACUUM INTO) plus a copy of config.yaml
internal/tlscert/          self-signed certificate generation for the HTTPS listener
internal/importer/        Completed Download Handling: fetches provider_completed
                            downloads' files to local disk over plain HTTP
internal/qbittorrent/     qBittorrent Web API compat shim (torrent-shaped adds)
internal/sabnzbd/          SABnzbd API compat shim (NZB-shaped adds)
internal/api/               native versioned REST API (/api/v1), what the UI runs on
web/                          React SPA (embedded via go:embed — see web/webui.go)
packaging/                  the systemd unit shipped in every release
docs/                        this documentation
```

## Adding a provider

See [Providers](providers.md#adding-a-new-provider) for the full guide and the
interface shapes. The short version: a new provider is a new subpackage under
`internal/debrid/`, implementing only the interfaces the service genuinely
supports, then registered in `knownProviders` and `knownProviderCapabilities` in
`cmd/acervinode/main.go`. Implementing an interface the service can't actually
back is worse than leaving it out — an unregistered kind is never routed to that
provider, while a stub gets routed adds it can only fail. Neither compat shim,
the database layer, nor `internal/api` needs to change: they only ever depend on
the interfaces, never on a concrete provider package. Adding AllDebrid touched
none of them.

A provider can also implement optional interfaces the rest of the code checks
for: `AccountProvider` (plan and usage in Settings), `TorrentInfoProvider`
(add-form previews) and `GroupedDownloads` (one download standing for several
of the provider's own items, as a Premiumize Mega folder import does; the
importer folds them out of the listing). Map failures onto the sentinels in
`internal/debrid` — `ErrRateLimited`, `ErrHostNotSupported`,
`ErrTorrentInfoUnsupported`, `ErrCacheCheckUnsupported`, and `ContainerError`
for a link the provider answers with the links inside it — rather than
inventing parallel ones.

## Releases

Cut by tagging `v*` — `.github/workflows/release.yml` builds the frontend, then
cross-compiles version-stamped (`-ldflags "-X main.version=..."`) Linux amd64/arm64
binaries and attaches them, each bundled with
[packaging/acervinode.service](../packaging/acervinode.service), to a GitHub
release. No Docker image and no packaged Windows build — not currently planned
(see the [roadmap](../ROADMAP.md)).
