# qBittorrent API compatibility

`internal/qbittorrent` implements enough of qBittorrent's real Web API
(`/api/v2/...`) that Sonarr, Radarr, and other \*arr apps configured with a
"qBittorrent" download client work against AcerviNode without any special-casing
on their end. This is the same integration point
[decypharr](https://github.com/sirrobot01/decypharr) uses.

Every download added through this shim is `added_via: "arr"` — auto-fetched
to local disk by Completed Download Handling and shown in the web UI's
Managed tab — see [Providers](providers.md#managed-vs-manual).

The reverse holds too: **this shim only ever reports, or acts on, Managed
downloads.** A Manual one — added by hand, or discovered already sitting in the
provider account — is invisible here and cannot be deleted, relabelled or
inspected through it. That is not something \*arr category scoping would
have taken care of: the `GetItems` loop in both Sonarr's and Radarr's client
reads each item's category and never filters on it, so every row reported used
to land in their queue, where a Manual copy of an episode makes Sonarr's
`QueueSpecification` reject the real grab. See `database.ListManagedDownloads`.

## Why emulate qBittorrent specifically

\*arr apps don't have an "AcerviNode" client type — they only know how to talk to
download clients whose protocol they recognize. qBittorrent's Web API is one of the
most widely supported client types across the \*arr ecosystem, so emulating it
gives AcerviNode a drop-in integration path with zero changes required on the
\*arr side.

## Endpoints implemented

| Endpoint | Purpose |
|---|---|
| `POST /api/v2/auth/login` / `logout` | Cookie-based session, matching qBt's own auth flow |
| `GET /api/v2/app/version` / `webapiVersion` | Probed by \*arr apps when you click "Test" |
| `GET /api/v2/app/preferences` | Reports `save_path` (AcerviNode's `download_dir`) plus fixed "disabled" values for every seeding/ratio/queueing field AcerviNode has no concept of. **Not optional** — confirmed against Sonarr's own source (`QBittorrentProxyV2.GetConfig`, called by `TestConnection`), this is the *first* request a real Sonarr/Radarr "Test" makes, before anything else. Missing entirely (a plain 404) until found live — every "Test" failed outright, regardless of how correctly everything else was configured |
| `POST /api/v2/torrents/add` | Accepts a magnet URL or a multipart `.torrent` file upload, plus a `category` and an optional `savepath`. A supplied `savepath` is namespaced by the download's own name (`<savepath>/<name>`), the way real qBittorrent puts content *into* it — stored verbatim it became a directory shared by every download sent the same one, which cleanup could then remove wholesale. Sonarr and Radarr never send `savepath`; LibriNode can. For a `.torrent` upload the infohash is read from the file itself (SHA-1 of the raw `info` dictionary), which is the value Sonarr/Radarr track the grab by. If the provider cannot report the add yet, the download is named after the torrent's own name from the same file, never its infohash (`internal/torrentfile`) |
| `GET /api/v2/torrents/info` | Lists tracked **Managed** torrents, optionally filtered by `hashes` and `category` — polled repeatedly while a download is active |
| `GET /api/v2/torrents/properties` | Per-torrent detail (save path, size, ...). Managed only — a Manual download's hash is a `404` |
| `GET /api/v2/torrents/files` | Per-file listing, used by \*arr apps to map imports. Managed only, like `properties` |
| `POST /api/v2/torrents/delete` | Removes a torrent, optionally deleting its files (`deleteFiles=true` — see [Local file deletion](providers.md#local-file-deletion)). Also records a delete tombstone (see [Managed vs. Manual](providers.md#managed-vs-manual)) so a download an *arr app just removed isn't rediscovered as a fresh Manual download on the very next tick. Stops any in-flight fetch for it first, and waits for that to happen, so the fetch cannot recreate what the delete removes — see [Providers](providers.md#canceling-an-in-flight-fetch-on-delete). A Manual download's hash is ignored |
| `GET /api/v2/torrents/categories` / `POST createCategory` | Category bookkeeping — categories are stored on the AcerviNode side and echoed back, not interpreted |
| `POST /api/v2/torrents/setCategory` | Changes an already-tracked torrent's category — called by Sonarr/Radarr's `MarkItemAsImported` when a separate "post-import category" setting differs from the add-time one (confirmed against their real source: an optional setting, not part of the default add flow). Auto-registers the category the same permissive way `createCategory` does, rather than replicating real qBittorrent's stricter "category must already exist" 409. `hashes=all` covers Managed downloads only, so a post-import step cannot relabel every Manual download in the account |
| `POST /api/v2/torrents/setShareLimits` / `topPrio` / `setForceStart` | Accepted as no-ops — called by Sonarr/Radarr only when specific optional client settings are enabled (seed ratio/time limits, "First" queue priority, "Force Start" initial state; confirmed against their real source), and AcerviNode has no seeding, priority-queue, or paused-state concept to actually apply them to. Returning success (rather than 404) is what lets an add complete normally for a user who has one of these turned on |

## State mapping

AcerviNode's internal `downloads.state` column (`queued` → `downloading` →
`provider_completed` → `ready_for_import` → `error`) is translated to the specific
qBittorrent state strings \*arr apps pattern-match on at the HTTP boundary in
`internal/qbittorrent/torrents.go` — the internal state machine stays
provider-agnostic, and only this translation layer needs to know qBittorrent's
specific vocabulary:

| Local state | qBittorrent state | Why |
|---|---|---|
| `queued` | `queuedDL` | Not yet accepted by the provider |
| `downloading` | `downloading` | Provider is fetching it |
| `downloading`, no seeders and no speed | `stalledDL` | See [Stalled torrents](#stalled-torrents) |
| `provider_completed` | `downloading` | Provider is done, but [Completed Download Handling](providers.md#completed-download-handling-internalimporter) hasn't fetched the files to local disk yet — reporting `pausedUP` here would send Sonarr's import step looking for files that don't exist yet. `progress` is the local copy's progress while one is running, and `0` while none is (before the first attempt, and through the backoff after a failed one) — never the provider's `1.0`, which real qBittorrent only ever reports once every piece is local |
| `ready_for_import` | `pausedUP` | Files are actually on disk. Not `uploading` — AcerviNode never actually seeds locally at all (the provider does any seeding, server-side), and `pausedUP`/`stoppedUP` are the only states that let Sonarr/Radarr's own `CanMoveFiles`/`CanBeRemoved` become true (confirmed against their real source), unlocking a real hardlink/move instead of always falling back to copy-only, and letting "Remove completed downloads" actually clean up afterward |
| `error` | `error` | Either the provider itself reported a failure (e.g. TorBox's own "Error" state, or a stalled/no-seeds torrent — see [Providers](providers.md#state-mapping)) or Completed Download Handling gave up after exhausting its own fetch retries |

### Stalled torrents

A torrent the provider is still downloading, whose last poll saw **no seeders
and no download speed**, is reported as `stalledDL` instead of `downloading`.
Not while the provider names a stage (such as Premiumize's `processing`, its
upload of a finished torrent into cloud storage, which has no swarm to report).
Sonarr and Radarr map `stalledDL` to a Warning, "stalled with no connections"
(confirmed against their source). A Warning is only a flag: it does not trigger
failed-download handling, so nothing is blocklisted automatically — the
operator decides whether to wait or remove it.

Found on the first production burn-in: a dead torrent re-grab sat at 0 seeds and
no progress while Sonarr showed it as healthy. TorBox only sometimes says so
itself — its explicit `stalled (no seeds)` state is already an `error` (see
[Providers](providers.md#state-mapping)) — and that one reported `checking`.

The rule errs toward `downloading`, because a false warning is noise:

- only the cached live status is read, never the provider, and a row with no
  cached status yet (just after a restart) is not stalled;
- seeders **and** speed must both be zero — seeders during a lull, or speed from
  peers that are not full seeds, is a working torrent;
- only `downloading`: in `provider_completed` the provider's speed is 0 because
  it has finished and AcerviNode's own fetch is running;
- a torrent added less than 5 minutes ago is still connecting.

`GET /api/v2/torrents/info`'s `eta` field reports the provider's live ETA
(seconds) for the download. It is fast-moving and purely informational, so it
is never persisted — it comes from `database.DB.LiveStatus`, the in-memory
cache `internal/importer`'s poll fills. **This shim makes no provider call of
its own**: polling it cannot cause provider traffic, so `eta` is as fresh as
the last poll and no fresher. See
[Providers](providers.md#the-compat-shims-are-a-wall-they-read-they-never-fetch).

When no ETA is known — nothing polled for the row yet, which is the common case
right after an add, or a provider that reports none — `eta` is `8640000`
(100 days), qBittorrent's own value for "unknown". Sonarr and Radarr special-case
exactly that number in `GetRemainingTime` and read it as no estimate. It used to
be sent as `0`, which they read as *zero seconds remaining*. Anything over a
year is normalised to the same value, since they treat that as unknown anyway.

`progress` while `state` is `downloading` *and* the local state is
actually `provider_completed` reports internal/importer's own live local-
transfer progress (files being fetched to disk), not the provider's own
download progress — already `1.0` by that point — see
[Providers](providers.md#live-fetch-progress).

`GET /api/v2/torrents/info` also reports `num_seeds`/`num_leechs`/`dlspeed`
— real qBittorrent's own field names for swarm visibility — the same fresh,
never-persisted treatment as `eta`. Found missing live: TorBox reports
`seeds`/`peers`/`download_speed` on every torrent, but nothing anywhere in
AcerviNode ever captured or surfaced them before, which only became obvious
watching a real, genuinely uncached torrent download (TorBox's own
instant-cache path never shows meaningful swarm data at all). Sonarr/
Radarr's own `QBittorrentTorrent` model doesn't read these fields, so this
is for direct API inspection or a real qBittorrent-compatible client, not
something that changes *arr behavior.

`GET /api/v2/torrents/info` also reports `ratio`/`ratio_limit`, always `0`
— AcerviNode never actually seeds a torrent locally at all (the provider does
any seeding, server-side), so there's no real ratio to report, and `0`/`0` is the
honest answer. Unlike swarm info above, this *does* change real *arr
behavior: Sonarr/Radarr's own `HasReachedSeedLimit` (confirmed against
their real source) treats `ratio_limit >= 0 && ratio_limit - ratio <=
0.001` as "done seeding," one of the two conditions gating whether they'll
actually hardlink/move a completed torrent's files (see `state`'s own
`pausedUP` entry above) instead of always falling back to copy-only.
`0`/`0` satisfies this unconditionally, regardless of a user's own
configured seed-ratio settings.

`GET /api/v2/torrents/info`'s `save_path` and `content_path` are deliberately
different values, not a typo — this is real qBittorrent's own split (`save_path`
is the shared per-category base directory, `content_path` is one torrent's own
content root beneath it), and Sonarr/Radarr's own source (`QBittorrent.cs`'s
`GetItems`, confirmed directly, identical in both apps) only ever resolves a
completed download's import location from `content_path`, first checking it's
*not equal* to `save_path` as a sanity guard — for a real qBittorrent, a match
there means something's misconfigured, and Sonarr/Radarr refuse to import
rather than risk the wrong directory. AcerviNode's own `save_path` (the
per-download database column) is already the real content root a completed
download's files live in, i.e. exactly what real qBittorrent calls
`content_path` — reported as such, with the API response's own `save_path`
synthesized as its parent directory purely so the two are never equal. Found
live: `content_path` wasn't sent at all before this, which doesn't trigger the
"paths match" warning either — Sonarr/Radarr's own `ContentPath` property
just decodes to `null`, which isn't equal to `save_path`, so `GetItems` used
that `null` to resolve the import path anyway, meaning **no completed Managed
torrent could ever actually be imported through this shim** until this was
fixed (`toTorrentInfo`).

With a `savepath` supplied at add time, that same split comes out exactly as
real qBittorrent reports it: the stored path is `<savepath>/<name>`, so
`content_path` is the per-download directory and the derived `save_path` is
precisely the directory the client asked for.

## What's not emulated

Anything not needed for add/track/resolve/delete and the \*arr "Test" flow — RSS,
search, peer/tracker detail, speed limits, and the rest of qBittorrent's full
surface aren't implemented and aren't planned unless a real integration need shows
up.
