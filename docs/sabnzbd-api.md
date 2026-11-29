# SABnzbd API compatibility

`internal/sabnzbd` implements enough of SABnzbd's real API (`/api?mode=...`) that
\*arr apps configured with a "SABnzbd" download client work against AcerviNode
without any special-casing on their end — the same integration decypharr offers
alongside its qBittorrent shim.

Every download added through this shim is `added_via: "arr"` — auto-fetched
to local disk by Completed Download Handling and shown in the web UI's
Managed tab — see [Providers](providers.md#managed-vs-manual).

The reverse holds too: **this shim only ever reports, or acts on, Managed
downloads.** A Manual one — added by hand, or discovered already sitting in the
provider account — is invisible here and cannot be deleted, relabelled or
inspected through it. That is not something \*arr category scoping would
have taken care of: SABnzbd's `GetQueue`/`GetHistory` in both Sonarr and
Radarr read each item's category and never filter on it, so every row reported used
to land in their queue, where a Manual copy of an episode makes Sonarr's
`QueueSpecification` reject the real grab, and a Manual row in history
reporting `Failed` triggers failed-download handling. See `database.ListManagedDownloads`.

## Why offer this alongside the qBittorrent shim

Some \*arr setups are already standardized on a SABnzbd-shaped client, or use
SABnzbd-specific features in their import logic. Offering both compat shims means
AcerviNode is a drop-in replacement either way a user already has things
configured, rather than forcing a client-type migration just to adopt it.

## Auth model

Unlike the qBittorrent shim's cookie-based session, SABnzbd's real API checks an
`apikey` query parameter on every single request. AcerviNode checks it against the
configured `api_key` (see [Configuration](configuration.md)) on every call, no
login step required.

## Endpoints implemented

| `mode=` | Purpose |
|---|---|
| `version` | Probed by \*arr apps when you click "Test" |
| `get_config` | Category listing, plus `misc.complete_dir` — the configured download directory, always a rooted path. Sonarr's `GetCategories` only falls back to `fullstatus` when it is not rooted, and combines it with each category into `status.OutputRootFolders`, which its remote-path-mapping health check reads; this used to be sent empty |
| `addfile` | Multipart NZB file upload, plus a `cat` (category) and an optional `nzbname`. Without `nzbname` the job is named after the uploaded file minus `.nzb`, as real SABnzbd does — and that is the normal case: Sonarr and Radarr never send it. The name is also handed to the provider explicitly, so what is recorded and what the provider later reports match, which is what lets a lost add reply be reconciled by name (usenet has no hash) |
| `addurl` | Add by NZB URL. AcerviNode fetches the NZB itself, from the machine it runs on, as real SABnzbd does, and adds it exactly like an `addfile` upload — named by `nzbname`, or else by the server's `Content-Disposition` filename minus `.nzb`. Handing the link to the provider instead fails for any LAN link, such as Prowlarr's download proxy, because a debrid service's servers cannot reach it. Only if the fetch fails (not `200`, not an NZB, over 100 MB, or slower than 15 seconds) does the link go to the provider, as every `addurl` did before. The link carries the indexer's API key, so a failed fetch is logged by host only. Sonarr and Radarr never use `addurl` — they upload the file |
| `queue` | Active/pending downloads — polled repeatedly while a download is active |
| `history` | Completed/failed downloads |
| `fullstatus` | Basic server status, including `complete_dir` (see `get_config`) |
| `queue`/`history` with `name=delete` | Removes one or more downloads by `nzo_id` (comma-separated in `value`) — layered onto the same mode as the list it removes from, matching SABnzbd's real API shape rather than a separate delete mode. `del_files=1` also deletes the provider-side download and, since it was found not to previously (see [Local file deletion](providers.md#local-file-deletion)), the local files too. Every delete also records a tombstone (see [Managed vs. Manual](providers.md#managed-vs-manual)) so a download an *arr app just removed isn't rediscovered as a fresh Manual download on the very next tick. Stops any in-flight fetch first, and waits for it, so the fetch cannot recreate what the delete removes — see [Providers](providers.md#canceling-an-in-flight-fetch-on-delete). A Manual download's `nzo_id` is ignored |

## How NZB-shaped adds map onto a provider

TorBox and Premiumize both have a real usenet service (create, list, request a
download link, delete), so `addfile`/`addurl` calls translate directly onto the
provider's usenet calls via `debrid.UsenetProvider` — there's no fabrication or
protocol-bridging trick here: the provider genuinely does the usenet download.

**This shim needs a usenet-capable provider configured.** Not every debrid
service has one: AllDebrid has no usenet service at all, so an instance with
only AllDebrid configured still mounts this shim (both shims are always
mounted — see [Providers](providers.md#live-settings)) but every add fails with
no provider available. TorBox and Premiumize do usenet; Premiumize can refuse
an NZB it has had before (see
[Providers](providers.md#premiumize-internaldebridpremiumize)). Routing resolves per kind, so configuring both and setting
AllDebrid as `default_provider` does **not** break usenet adds — they fall
through to whichever configured provider actually supports the kind, see
[Providers](providers.md#multiple-providers-debridregistry).

## State mapping

Same approach as the [qBittorrent shim](qbittorrent-api.md): the internal
`downloads.state` machine is translated to SABnzbd's queue/history vocabulary only
at the HTTP boundary in `internal/sabnzbd/queue.go` and `history.go`. `queued`,
`downloading`, and `provider_completed` all stay in `/queue`. Only
`ready_for_import` moves to `/history` as `Completed`; `error` moves there as
`Failed` — either because the provider itself reported a failure (e.g.
TorBox's own "Error" state, or a stalled/no-seeds download — see
[Providers](providers.md#state-mapping)) or because Completed Download Handling
gave up after exhausting its own fetch retries. That includes a usenet download
TorBox marked complete but never unpacked: nothing is fetched, and it ends as
`Failed` with a `fail_message` listing what was delivered, so Sonarr blocklists
it and searches again — see
[Providers](providers.md#when-torbox-does-not-unpack).

`/queue`'s `status` field reports real SABnzbd's actual sub-phase strings, not
just a flat `Downloading` for everything still in progress — TorBox's usenet
service runs its own SABnzbd-style post-processing (par2 verify/repair,
archive extraction) server-side before a download is retrievable, and
Sonarr/Radarr's own `SabnzbdDownloadStatus` enum already has first-class
support for reporting it (see
[Usenet post-processing states](providers.md#usenet-post-processing-states)
for the full story, including a real bug in a comparable project this was
modeled on avoiding):

| Local state | `status` | Why |
|---|---|---|
| `queued` | `Queued` | Not yet accepted by the provider |
| `downloading` | `Downloading` / `Verifying` / `Repairing` / `Extracting` | Plain transfer, or one of TorBox's own post-processing sub-phases, if currently known — including TorBox's generic `"processing"` state (live-confirmed, held for several minutes on a real 6.8GB download), reported as `Verifying` since it has no exact real-SABnzbd equivalent. Premiumize's upload of a finished download into its cloud storage is reported the same way |
| `provider_completed` | `Moving` | The provider itself is done; [Completed Download Handling](providers.md#completed-download-handling-internalimporter) hasn't fetched the files to local disk yet — Sonarr's import step needs them there first, so this deliberately still isn't reported as done |
| `ready_for_import` (moves to `/history`) | `Completed` | Files are actually on disk |
| `error` (moves to `/history`) | `Failed` | See above |

`mode=queue`'s `timeleft` field (`H:MM:SS`, matching real SABnzbd) reports the
provider's live ETA for the download. It is fast-moving and never persisted —
it comes from `database.DB.LiveStatus`, the in-memory cache
`internal/importer`'s poll fills (see `formatTimeLeft` for the formatting).
**This shim makes no provider call of its own**: polling it cannot cause
provider traffic, so `timeleft` is as fresh as the last poll and no fresher.
The same is true of `kbpersec`, which is summed from that cache rather than
fetched. See
[Providers](providers.md#the-compat-shims-are-a-wall-they-read-they-never-fetch).

`percentage`/`mbleft` while `status` is `Moving` (the local state is
`provider_completed`) report internal/importer's own live local-transfer
progress (files being fetched to disk), not the provider's own download
progress — already 100% by that point — see
[Providers](providers.md#live-fetch-progress).

`mode=queue` also reports a top-level `kbpersec` — real SABnzbd's own
aggregate download speed, summed across every active download (confirmed
against SABnzbd's real API docs: there's no per-slot speed field to match
even if AcerviNode wanted one — speed is queue-wide there). Found missing
entirely while auditing what information AcerviNode passes through: TorBox
reports `download_speed` on every usenet download too, but nothing captured
or summed it before.

`mode=history`'s slots report `bytes` (the download's total size) —
confirmed against Sonarr's real source (`SabnzbdHistoryItem`/`Sabnzbd.cs`'s
`GetHistory`) that it's read directly into the download item's own
`TotalSize`, not just cosmetic. Found missing during an API-parity audit:
every completed/failed item was reporting size `0` in Sonarr/Radarr's
Activity view. `nzb_name` and `download_time` are also real fields on this
response but confirmed unused by Sonarr's parsing — not added.

## Categories

Unlike qBittorrent's `createCategory`, **real SABnzbd has no API to create a
category on the fly** — categories can only be pre-configured through
SABnzbd's own admin interface, and Sonarr/Radarr's own `TestCategory()`
(confirmed against their real source) explicitly rejects a category that
doesn't already exist there, with a `DownloadClientValidationCategoryMissing`
validation error. AcerviNode's SABnzbd shim faithfully has the same
limitation — reactive category tracking (`addfile`/`addurl`'s own `cat=`
parameter registers a category the moment something uses it) can't help
here, since Sonarr/Radarr's Test step runs *before* anything is ever added.

Found live: a user configuring a brand new category in Radarr's SABnzbd
client got rejected outright on a fresh instance, since nothing had ever
told AcerviNode about that category name yet. The fix is the web UI's
Settings → Categories section: registering a category there (even with no
save-path override — the path field is optional) calls
`POST /api/v1/settings/categories` under the hood for *both* compat shims,
so it's immediately visible to `mode=get_config` and passes Radarr/Sonarr's
Test — the AcerviNode-side equivalent of pre-creating the category in real
SABnzbd's own admin UI first.

Every well-known \*arr-app *default* category is also pre-registered
automatically — `cmd/acervinode`'s `defaultArrCategories`, confirmed
directly against each app's real source
(`SabnzbdSettings.cs`/`QBittorrentSettings.cs`): Radarr's SABnzbd default is
`"movies"`, Sonarr's is `"tv"`, Lidarr's is `"music"`, Readarr's is
(genuinely, confirmed, not a typo) capitalized `"Readarr"` — category
comparisons are case-sensitive, matching a plain C# string `==` check in
`TestCategory()`. A user who never customizes an \*arr app's own default
category field hits zero setup friction at all; a custom name still needs
the manual registration step above.

This seeding happens exactly once, ever — the very first time AcerviNode
starts (`liveSettings.SeedDefaultCategoriesOnce`, guarded by a persisted
`default_categories_seeded` flag) — not unconditionally on every startup the
way it originally worked. Each default is folded into `category_paths`
(with an empty path override) exactly as if a user had registered it by
hand through the Settings UI, which is what makes it a genuinely normal
category from that point on: editable and, via `DELETE
/api/v1/settings/categories/{category}`, actually deletable. The old
every-startup behavior made deletion pointless — a default a user removed
would always silently reappear on the very next restart, since nothing
recorded that it had ever been intentionally removed. Deleting one now
persists; if the *arr app it belongs to is still actively configured with
it, it simply gets re-registered the next time it's declared again (e.g.
its own Test step), same as it would against a real install — deletion
forgets what's known right now, it doesn't block the name forever.

The qBittorrent shim doesn't have this problem: Sonarr/Radarr's own
`TestCategory()` for qBittorrent calls `createCategory` automatically for a
missing category (confirmed against their real source) before failing — see
[qBittorrent API compatibility](qbittorrent-api.md).

## What's not emulated

RSS, server switching/priorities, speed limits, and the rest of SABnzbd's full
surface aren't implemented and aren't planned unless a real integration need shows
up — the goal is \*arr compatibility, not a full SABnzbd reimplementation.
