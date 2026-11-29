# Working on AcerviNode

Read this before touching anything. The `docs/` tree explains **what the system
does**; this file explains **how to change it without breaking things**, and
concentrates on what you could not infer from the code alone.

---

## What it is, in one paragraph

A self-hosted download client for **debrid services** (TorBox, AllDebrid,
Premiumize). It
impersonates qBittorrent and SABnzbd so Sonarr/Radarr/Lidarr/Readarr can hand it
grabs, sends them to a debrid provider, waits for the provider to finish, then
fetches the resolved files to local disk over plain HTTP. One static Go binary
with an embedded React dashboard and a pure-Go SQLite database. ~47k lines of
Go (more than half of it tests), ~9k of TypeScript. Linux + systemd is the
packaged deployment.

**Managed vs Manual** is the central distinction. Managed downloads (added by an
\*arr app, or by hand through the UI marked as Managed) are auto-fetched to
disk. Manual ones — added directly, or *discovered* already sitting in the
provider account — are never auto-fetched; you browse and grab files on demand.
Almost every behavioural question ("does cleanup touch this?", "does the
watchdog?") resolves to which of the two it is.

## Read these, in this order

| Doc | What you get |
| --- | --- |
| `README.md` | Feature list, and an honest "what this is and isn't" |
| `docs/providers.md` | The provider layer, routing, and every hard-won provider quirk |
| `docs/api.md` | `/api/v1`, the add endpoints, and the add form's client-side behaviour |
| `docs/configuration.md` | Every setting, its default, and whether it needs a restart |
| `docs/development.md` | Build, test, deploy |
| `ROADMAP.md` | What is built, what is deliberately not, and the parity list against rdt-client/decypharr |
| `CHANGELOG.md` | Why things are the way they are. Long, and worth grepping before proposing a change |

---

## First, every session: the daily Premiumize API check

**The aim is to import a Mega folder through Premiumize's own API, as soon as
it has a way.** Until then AcerviNode rebuilds the tree itself: `internal/mega`
reads the layout from Mega, and `premiumize/folders.go` recreates it in the
cloud and tracks the transfers as one download. Neither of Premiumize's
official sources offers a way to add a folder with its layout. So at the start
of every session, run this in WSL:

```sh
python3 -I /root/premiumize-api-watch/check.py
```

It does nothing if it already ran that day. Otherwise it fetches Premiumize's
API docs (`https://www.premiumize.me/api`) and its SwaggerHub listing
(`https://api.swaggerhub.com/apis/premiumize.me/api`), and diffs each against
the last snapshot kept beside it. Trust the docs page over SwaggerHub: it is
newer, calls SwaggerHub "the old SwaggerHub spec", and documents more.

- **Tell the user what it found**: one line if nothing changed, and every
  change in full. They want to hear about any new feature, not only this one.
- **What would count as the folder import:** a new endpoint, or a new
  `transfer/create` parameter, that takes a folder link; a container answer
  that carries paths or makes one transfer for the whole folder; or a path on
  `transfer/list` items.
- **Baseline, 2026-11-28:** `transfer/create` takes `src`, `folder_id` and
  `password`. A container comes back as `type: "container"` with its links,
  which the docs say to "submit one by one". Nothing in the Folders section
  takes a link. The docs list three things the old spec lacks, none used
  here yet: `transfer/retry` ("Re-queues a failed transfer"), that
  `password`, and a `path` for `folder/list`. SwaggerHub's newest version is
  1.7.2, last modified 2023-11-14.
- **When the folder import appears,** verify it live first, with a Mega folder
  that has a subfolder. Ask the user for one, and never write its key into the
  repo. Then move the import onto it, keeping the client-side rebuild until
  the official route is verified end to end: tree, status, files, zip and
  delete.
- **The docs lag behaviour**, so a live Premiumize test is a check too. If
  `transfer/create` answers a Mega folder link with anything but
  `type: "container"`, that is the change, whatever the docs say.
- If the script is missing (this WSL box has been rebuilt before), fetch both
  URLs by hand and compare them with the baseline above.

---

## The seams

- **`internal/debrid`** defines `TorrentProvider`, `UsenetProvider`,
  `WebDownloadProvider`. A new provider implements these and nothing structural
  changes. `debrid.Registry` indexes providers **by name, not by service type**
  — that split is what allows two accounts on one service (`providers.<name>.type`).
- **`internal/importer`** is the tick loop: refresh status from providers, fetch
  completed downloads to disk, run cleanup/watchdog. Most background behaviour
  lives here.
- **`internal/api`** is `/api/v1` plus the two compat shims
  (`internal/qbittorrent`, `internal/sabnzbd`).
- **`web/src/detect.ts`** is the add form's whole brain — type detection,
  encoding unwrapping, batch parsing. Pure functions, heavily tested. See the
  invariants below before editing it.
- **Settings** flow: `internal/config` holds the struct, `cmd/acervinode/settings.go`
  persists and applies live, `internal/api` exposes them, `web/src/components/Settings.tsx`
  renders them. Adding one means touching all four plus `web/src/api.ts`.

Sentinel errors matter: `debrid.ErrNoProvider`, `ErrRateLimited`,
`ErrHostNotSupported`, `ErrTorrentInfoUnsupported`, `ErrCacheCheckUnsupported`.
They are resolved through `errors.Is` across wrapping layers, and
`debrid.ContainerError` (a link answered with the links inside it) through
`errors.As` — map new provider failures onto them rather than inventing
parallel ones.

---

## Invariants — rules that look arbitrary and are not

Break one of these and something subtle goes wrong later. Each was learned by it
going wrong.

**`detect.ts` must stay pure.** Behaviour that is a user preference is threaded
through `DetectOptions`, never read from module state. A module-level flag would
make the property sweep order-dependent and non-deterministic.

**A decode is only kept if it *lands* on a magnet, infohash or URL.** A bare
40-hex infohash is itself valid base64 and decodes to binary noise. Accepting
decodes on their own merit destroys it. Two guards exist: `isRecognisable`
returns early, and `decodeOnce` rejects control characters. Do not remove either.

**`isRecognisable` requires a single token.** The scheme tests only anchor at the
start, so without the whitespace check a decoded *list* beginning with a magnet
is swallowed whole as one enormous link.

**`sanitizeBatch` must be idempotent.** The input field is rewritten with its own
output, so a value that changes again on the next pass is a link that differs
from the one shown. Two bugs have already lived here.

**`normalizeWebLink` must return the trimmed value when empty.** Callers test the
result against `""` to decide whether a link was supplied; returning the
untrimmed input let a whitespace-only link reach the provider.

**Add and check-cached must normalise identically.** TorBox keys a web
download's cache entry on an MD5 of the link, so normalising one and not the
other answers about a string that never gets added.

**`added_via` cannot distinguish a hand-added Managed download from an \*arr
grab** — both are `arr`. The distinction is that the add endpoints record
`delete_after_fetch`/`keep_files` only when the caller supplies them, so an
\*arr grab leaves them `NULL`. The stored NULL *is* the distinction; do not
"fix" it with a special case.

**Explicit `provider=` is never redirected.** The add path falls back across
three axes (kind → file host → credentials), but only for a provider *it* chose.
A caller who named one asked for that account specifically.

**Migrations are forward-only and numbered.** Never edit a shipped migration.
Several tests assert the count; update them when you add one.

**SQLite is one connection with WAL.** Slow writes block everything, which is why
WAL exists. Do not add a second connection without understanding why there is one.

**The compat shims are a wall: they read, they never fetch.** An \*arr app must
never be able to cause a provider request. `internal/importer`'s poll is the only
thing that talks to a provider; the shims read rows and `database.LiveStatus`.
Re-introducing a provider call there makes load a function of how many \*arr apps
are connected and how fast they poll — which is what it used to be, and what
caused the rate limiting. Verified by packet capture, not by inspection.

**The stuck-download watchdog is Managed-only.** A Managed download has the \*arr
import pipeline waiting on it, so a permanently stuck row blocks something.
Nothing waits on a Manual download — that is what Manual means — so erroring one
destroys what the operator meant to fetch later. This reverses an earlier
decision that covered both; do not "restore" it.

**`updated_at` means "something moved", and a provider may have to say so.**
Premiumize can hold an NZB at 0%, and any transfer at 99.9% during its cloud
upload, for longer than the stuck timeout. `DownloadStatus.Activity` exists
for that: only a *change* counts, and Premiumize counts only a *falling* time
left. Do not bump `updated_at` on every poll, or on any change of estimate —
either blinds the watchdog.

**A pending \*arr add is claimed exactly once.** `pending_arr_adds` rows are
deleted on match, so a second untracked item cannot inherit an identity already
spent. The guards are provider, kind, expiry and single-use, and each fails the
suite when removed.

**`LocalStateFromProvider` and `ProviderErrorMessage` are a pair.** Anything
turning a provider status into a persisted row needs both halves: the state,
and — when that state is a failure — the provider's own reason. Only the
refresh path used to carry the reason, so a row *born* in `error` (discovery
adopting an already-failed item; an add the provider accepts and immediately
fails) stored no explanation at all. Nothing repairs that later, which is what
makes it permanent rather than merely late: refresh only updates rows still
present in a listing, and missing-detection skips a row already in `error`.

**The compat shims are Managed-only, for reads *and* actions.** They list
Managed downloads only, and delete, `setCategory`, `properties` and `files` all
refuse a Manual row. Do not rely on \*arr category scoping to hide Manual
downloads: the `GetItems` loop in both Sonarr's and Radarr's clients reads each
item's category and never filters on it, so everything a shim reports lands in
their queue — where a Manual copy of an episode makes `QueueSpecification`
reject the real grab, silently. Checked against their source, not assumed.

**`resolveDestDir`'s verbatim `save_path` branch is load-bearing — do not
"namespace" it there.** After a fetch, `UpdateDownloadSavePath` writes the
resolved destination back into `save_path`, so returning it as-is is what every
already-downloaded row depends on; appending the name would turn
`<dir>/<cat>/<name>` into `<dir>/<cat>/<name>/<name>` and break cleanup for all
of them. An \*arr-supplied `save_path` is namespaced *at add time* instead
(`qbittorrent.namespaceSavePath`), and `removableDestDir` refuses to
`os.RemoveAll` any destination that does not end in the download's own name,
which is what protects rows written before that existed.

**Every delete cancels the fetch first, and a deliberate cancel is not a
failure.** All three delete paths call `CancelFetch` before touching anything,
or the fetch recreates what the delete removed. `CancelFetch` cancels with the
cause `errFetchCancelled`, and only that cause skips `handleFailure`. Do not
"simplify" it to "ignore `context.Canceled`": the idle-stall timeout ends a
fetch the same way, and stalls would silently stop retrying. Do not replace it
with "is the row still there?" either — that races the delete.

**Fetches run in a pool; `Tick` waits for it and `Run` does not.** A tick hands
due downloads to the pool (`dispatch`) and returns, which is what stops one large
download holding up every other. Do not make `Run` wait for its fetches again,
and do not turn the limit back into a per-tick semaphore: a fetch outlives its
tick, so the limit has to be checked under the same lock as registration
(`startFetch`). A freed slot is refilled only after a *success*, the one outcome
that takes the row out of the due set — refilling after a failure could pick the
same row straight back up and spin. `Tick` still waits, because fifty tests call
it and then inspect the result.

**`addurl` fetches the NZB here first, and never logs the link.** Handing the
link straight to the provider fails for any LAN link (Prowlarr's proxy, a local
indexer), since a debrid service's servers cannot reach it. The fallback to
the link stays: it keeps working whatever worked before. The link carries the
indexer's API key — `fetchNZB` strips `*url.Error` and reports the host only.
Its tests are offline by construction: `TestMain` allows loopback only.

**A Premiumize NZB is never named after its link.** The native add passes the
link as the name, and Premiumize names the transfer — so the download and its
folder — after the uploaded file. An indexer link carries its API key.
`AddNZBURL` therefore drops a name containing `://` and uses the server's file
name or the path, never the query.

**A grouped download's transfers never become downloads of their own.** A Mega
folder on Premiumize is one download standing for many transfers, and its id
(`folder:<cloud folder>:<transfers>`) is the only record of which. `refreshKind`
folds them out of the listing and puts the group's own status in
(`foldGroups`), also for a group deleted moments ago. Skip that and every file
is adopted as a Manual download while the folder itself is flagged vanished.
`groupFiles` errors on a short folder rather than return part of it, or the
importer fetches half a folder and calls it done.

**A provider's placeholder name must never reach a new row.** The first name
stored becomes the download's folder on disk, and nothing renames a row that
already has a hash. Premiumize reports `Foo` for a magnet still resolving, and
the uploaded file's name for a `.torrent` it has to download, switching back
and forth until it finishes. Its provider substitutes the magnet's `dn` or the
torrent's own name, read from the upload (`internal/torrentfile`), and both
add paths fall back on the torrent's own name when the provider cannot report
the add yet. The name is refused unless it is one plain path element.

**A refresh is ordered by the provider's record time, not ours, and never
moves `provider_completed` backwards.** TorBox's bulk listing can answer a
later request with an older record, so `fetchedAt` alone let stale answers win
and knocked rows mid-copy back to "downloading 0%". `refreshGuardAllows` orders
by `ProviderUpdatedAt` when both sides have one (equal or missing falls back to
`fetchedAt`), keeps the last record time across an undated update, and
`RefreshFromProvider` never moves `provider_completed` to `downloading`/`queued`
— the safety net for a provider with no record time. Do not "simplify" either
back to fetch order: it is the bug.

**The qBittorrent shim never reports `1.0` before the files are local.**
`qbtProgress` reports `0` for a `provider_completed` row with no fetch in
flight, not the provider's `1.0`: the state there is `downloading`, and a client
that reads progress takes `1.0` as finished. It is shim-only on purpose — the
dashboard's `1.0` means "the provider is done", which is true, and the SABnzbd
shim's `Moving` at 100% is what real SABnzbd reports.

**`stalledDL` is a Warning, and must stay one.** The qBittorrent shim reports
a dead torrent (provider still downloading, no seeders, no speed, past a
5-minute grace, and naming no stage) as `stalledDL`, which Sonarr flags but does not fail. Do not
map it to `error` — that is also only a Warning in Sonarr, and loses the
"stalled" wording — and do not route it into failed-download handling: a torrent
with no seeds can still find one, and blocklisting is the operator's call.

**The packed-usenet check is usenet-only and conservative, on purpose.**
`packedOnly` keeps a usenet download TorBox never unpacked from being fetched,
and it ends Failed so Sonarr blocklists it. Do not extend it to torrents — a
RAR-only torrent is a legitimate release — and do not loosen what counts as
content: any file that is not plainly an archive or a recovery/metadata file,
images included, means "fetch it", because the alternative blocklists a release.
The one exception is a release's sample clip (`isVideoFile && namedLikeSample`),
and only while it is smaller than the archives together: it travels with the
post, and counting it as content let packed jobs through.

**Sample skipping never drops a download's main file.** `dropSamples` needs all
three of: a video, "sample" as a whole word or a sample folder, and a larger
non-sample video in the same download. That last condition is what makes it
safe on by default; do not relax it to name alone.

**The interval channels are wake-up signals and carry no value.** That is what
lets every send be non-blocking without losing a change: the reader takes the
current interval from config. Giving them a value again brings back the
drain-and-resend that could hang a settings save.

**Only a *refused* file request is retried per file.** `openFile` retries a
non-200 status with a fresh link; it deliberately does not retry link-resolution
failures (provider API errors, 429 included, which must reach the
download-level backoff) or transport errors (a silent server is the idle
timeout's job — retrying it multiplies the stall wait). Widening it looks like
an improvement and is not.

**A fetched file's size is checked against the server first, the provider
second.** `expectedTransferSize` trusts the response's own `Content-Length` and
falls back to the provider's reported size only when there is none. TorBox's
sizes were verified exact for torrents and web downloads, but not for usenet;
checking the provider's size first would fail every download of a kind whose
provider reports an estimate. Tighten it only after verifying that kind live.

---

## How to work here

**Verify live. Never guess.** Provider documentation is wrong often enough that
this is the project's defining discipline. Three real examples: TorBox's docs
claim comma-separated hashes for check-cached (repeated params is what actually
works), and AllDebrid's docs misdescribe their own response shape. Both were
found by making a real call.

The same discipline applies to *our own* notes, and `cooldown_until` is the
worked example. `docs/providers.md` recorded it for months as a probable
anti-abuse restriction, found during an incident where every listing returned
`200 OK` with zero items. It was hedged as unconfirmed, then treated as an open
question — and it was still wrong, because nobody had simply *sampled it twice*.
Two `GET /user/me` calls eight minutes apart settled it: the value advanced by 26
minutes and read as exactly `updated_at + 24h` to the second. It is a rolling
horizon that is permanently in the future and can never be reached, so it marks
nothing. Meanwhile the UI had been showing a red "TorBox is restricting this
account" banner whenever it was in the future — that is, always, on every
account — and the operator reported it as a real problem more than once.

Two lessons worth more than the fact itself. **A hedge is not a finding**:
writing "unconfirmed" bought years of nobody checking, when the check was one
extra API call. And **be careful what gets rendered in red**: a warning derived
from a field nobody understood sent every investigation down the wrong path,
including this project's own. To tell whether polling is really being limited,
read `GET /api/v1/status` — per-kind `error_count` and a real `429` mapped to
`debrid.ErrRateLimited` — not a provider field whose meaning was assumed.

**Every fix gets a failing test first, then a mutation check.** Write the test,
watch it fail, fix it, then revert *only the fix* and confirm the test fails
again. A test that passes either way protects nothing. This has caught bad fixes
repeatedly — including one where the test I wrote alongside a detector proved the
detector wrong before it shipped.

**Report what actually happened.** If a check was skipped, say so. If a claim is
reasoning rather than observation, mark it. "Local rows: 0" is *not* proof the
provider is clean — a provider-side dedupe returns 200 with no local row, so
things can sit in the account with nothing tracking them.

**Prefer pinning to changing.** Several behaviours here are genuinely ambiguous
(an uppercase A–F-only MD5 is indistinguishable from base32; the same infohash
with two display names). Those are tests that record the decision, not bugs.

---

## The environment

- Source lives on Windows at `c:\Code\AcerviNode`; it builds and runs under WSL
  at `/mnt/c/Code/AcerviNode`.
- **All testing happens in WSL**, including running the app itself. Do not
  install Go on Windows: Smart App Control blocks the test programs it builds.
  Run the suites on a copy in the Linux filesystem (exclude `web/node_modules`
  and `web/dist`), because file permissions under `/mnt/c` are not Linux ones.
- Go is not on the default PATH in a non-login shell:
  `export PATH=$PATH:/usr/local/go/bin`.
- The running instance is a **systemd service** on `:7846`: binary at
  `/opt/acervinode/acervinode`, config at `/etc/acervinode/config.yaml`, data
  and downloads under `/var/lib/acervinode`. **The current box (rebuilt
  2026-11-27) has no regular Linux user**, so commands run as root
  (`wsl -d Ubuntu -u root`) and need no `sudo`. On a box with a user, check
  whether `sudo` needs a password (`sudo -n true`) rather than assuming; if it
  prompts, ask — and **never write a password, an API key, or a provider token
  into a file**, this repo has a public remote. Credentials live in the
  instance's own `config.yaml`, mode 600.
- **The service does not autostart, and must not be re-enabled.**
  `systemctl disable acervinode` has been run, so after a WSL restart nothing
  is listening on `:7846` until someone runs `sudo systemctl start acervinode`.
  A connection-refused on that port almost always means it simply was never
  started rather than that anything is broken — check
  `systemctl status acervinode` before diagnosing further. Leave it disabled:
  a background poll running whenever WSL happens to be up adopts whatever sits
  on the configured accounts as Manual rows, flags them "no longer found" once
  they are removed elsewhere, and spends rate limit nobody asked it to spend.
  The current box holds only the operator's own Premiumize account, which they
  also use directly on Premiumize's site. A TorBox key added here would most
  likely be the account the real Proxmox instance uses, whose downloads would
  then turn up as ghost rows. Start it for a test, stop it afterwards.

**Deploy sequence — the frontend must be built first**, because the Go binary
embeds it:

```sh
cd web && npm run build            # embedded by web/webui.go
cd .. && go build -o /tmp/acervinode ./cmd/acervinode
sudo systemctl stop acervinode
sudo install -m 0755 /tmp/acervinode /opt/acervinode/acervinode
sudo systemctl start acervinode
```

`systemctl restart` alone will not pick up a new binary if you only ran
`go build ./...` — that compiles without producing the artifact that gets
installed.

---

## Traps that have actually cost time

**A shipped UI change can look absent for two different reasons.** `index.html`
is served `no-cache` and `assets/*` `immutable`, so a stale bundle is usually
*not* the cause. The two real causes have been: the edit silently not applying,
and **CSS specificity** (`.settings-card button` beat `.link-button`). Verify by
grepping the *source*, then the *served bundle*, with a string unique to the
change — grepping a non-unique string has produced false confirmation twice.

**Editing with Python patch scripts: assert the anchor is UNIQUE.**
`assert s.count(old) == 1` before replacing, not merely `old in s`. Asserting
"new present, old gone" is not enough and has already failed: factoring a guard
out of `Delete` so `Path` could share it replaced the first occurrence, which
was inside the new function's own body — `validateName` ended up calling itself,
recursed until the stack gave out, and took down the live service. Both
directions were satisfied; the old text *was* gone, from the wrong place. Also
match on trimmed line content rather than exact indentation, which is
inconsistent here — and an unasserted `str.replace` that silently no-ops remains
the other common way work goes wrong.

**Never put a backslash inside a `<<'PYEOF'` heredoc. There is no exception.**
`\\n` becomes a real newline, producing unterminated string literals. This is
documented, has been read, and has still been done repeatedly in a single
session — so treat it as a hard rule rather than a caution: write the script to
a file with the Write tool, or build the backslash with `chr(92)`.

**Rate-limit backoff blanks polling for a whole kind**, which presents as the UI
freezing rather than as an error. Check `GET /api/v1/status` before diagnosing a
"stuck" download.

**A mutation that does not compile looks like one that survived.** Checking for
`--- FAIL` alone cannot tell the two apart: a build failure prints no failing
test. Replacing a variable's use with a literal left it declared but unused — a
Go compile error — and read as a gap in the tests until the mutation was redone
so it compiled, at which point two tests caught it. Check that a mutant builds,
or grep for `^FAIL` and `build failed` too.

**SQLite cannot parse the timestamps this app stores.** They are written in Go's
`time.Time` format (`2026-09-30 11:28:11.156803248 +0000 UTC`), which `datetime()`
returns NULL for — so a `sqlite3` query comparing them fails silently rather
than loudly. A `CASE` built on one reported a provider delete as failed when the
tombstone plainly showed it confirmed (a `1h` expiry means confirmed, `30d`
failed). Compare the raw strings by eye, or query through the app.

**Provider-side state outlives local rows.** Deleting a download locally does not
always remove it at the provider, and the poller will re-discover it. After any
bulk test, verify the provider is clean, not just the database.

---

## Testing

```sh
cd web && npx tsc -b && npm run lint && npx vitest run   # 244 tests, 4 suites
go build ./... && go vet ./... && go test ./internal/... ./cmd/... -timeout 600s
```

Always pass `-timeout 600s` to Go tests and never wrap the run in an outer
`timeout` — doing so has produced a falsely green report.

The four frontend suites are example-based, **property/fuzz**, **boundary**, and
**adversarial**. The property sweep is the highest-yield: 15 invariants over
thousands of generated inputs, and it found two idempotence bugs nothing
hand-written would have. Run it deep with
`npx vitest run detect.property --testTimeout=180000`.

When a fuzz test fails, **suspect the generator first.** Two of its first
failures were harness bugs that read exactly like product bugs.

---

## Deliberate non-goals

Do not propose these; they are settled decisions, not oversights.

- **No Docker image, no Windows packaging.** Linux tarball + systemd.
- **No mount, nothing served.** Everything is fetched to local disk. This is the
  biggest difference from decypharr and it is a choice — see `ROADMAP.md` for the
  avenues if it is ever revisited.
- **Real-Debrid and Debrid-Link are unwritten** purely because no account
  exists to verify against. Writing them from documentation alone would produce
  two plausible implementations and no idea which work.
