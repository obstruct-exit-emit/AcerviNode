# Native API (`/api/v1`)

This is AcerviNode's own REST API — versioned, API-key authenticated, and the
exact same API the embedded web UI is built on. Nothing here is *arr-compat;
see [qBittorrent API](qbittorrent-api.md) and [SABnzbd API](sabnzbd-api.md) for
that surface.

## Auth

Every endpoint except `/health` and the ones listed below requires either
`Authorization: Bearer <api_key>` (see [Configuration](configuration.md)) or
a valid `acervinode_session` cookie from a signed-in login account (see
[Providers](providers.md#auth-login-accounts-and-roles) for the full
design). The API key is what Sonarr/Radarr/scripts always use, since they
can't do cookie logins; the web UI itself always uses a login session — a
person signs in with a username and password, there's no way to browse the
dashboard by pasting the API key in instead. Unlike a provider credential
(see `GET /api/v1/settings/providers`, which never echoes a provider's
actual key back), `GET /api/v1/settings/general` does return AcerviNode's own
`api_key` in plaintext — there's nothing to protect by hiding it from a
caller who already had to present it to reach the endpoint, and the whole
point of exposing it is so a human can find and copy it from the web UI
instead of digging through server logs or `config.yaml`.

Every `/api/v1/settings/*` endpoint (general config, providers, categories,
backups, user management) additionally requires the **admin** role — a
`member` login account gets `403`. There is exactly one exception:
`PUT /api/v1/settings/users/{username}/password`, so that any signed-in
account can change *its own* password without an admin doing it for them
(changing someone else's still requires admin). A member's access is
otherwise scoped to Manual downloads only; see the same Providers section
for exactly what that means and why.

Unauthenticated by design, since each needs to answer before any credentials
necessarily exist yet: `GET /api/v1/health`, `GET /api/v1/auth/status`,
`POST /api/v1/auth/login`, `POST /api/v1/auth/logout`,
`GET /api/v1/setup/status`, `POST /api/v1/setup`.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/health` | Unauthenticated liveness check — `{"status": "ok"}`. Answers as long as the HTTP server is up; it says nothing about whether polling is working, which is what `/api/v1/status` below is for |
| `GET` | `/api/v1/version` | `{"version": "..."}` — the build's version string, stamped at release time via `-ldflags "-X main.version=..."`. A build made without that (a plain `go build`) reports `0.0.0-dev` |
| `GET` | `/api/v1/providers` | `[{"name": "...", "torrent_capable": bool, "usenet_capable": bool, "webdl_capable": bool}]` — the providers you can actually use right now, in registration order. A provider holding no credentials is omitted entirely; contrast `GET /api/v1/settings/providers` below, which lists every registered provider whether configured or not. Capabilities are per provider, so a torrent-only one reports `usenet_capable: false` and never receives a usenet add |
| `GET` | `/api/v1/status` | `internal/importer`'s own health signals — meant for an external monitor (Uptime Kuma, Healthchecks.io, ...) to poll and alert on, not for the web UI. `{"last_tick_at"?: "...", "kinds": {"torrent"\|"usenet"\|"webdl": {"last_successful_list_at"?: "...", "rate_limited_until"?: "...", "error_count": N}}, "providers": [{"provider": "...", "kind": "...", "last_successful_list_at"?: "...", "rate_limited_until"?: "...", "listing_anomalous_since"?: "..."}]}`. `last_tick_at` proves the background tick loop itself hasn't stalled/crashed, regardless of what any one kind found; each kind's `last_successful_list_at` is when that kind's provider last answered a bulk listing call without erroring (a kind can look "stuck" — no state changes — while this keeps advancing just fine, e.g. TorBox's `cooldown_until`, see [Providers](providers.md#cooldown_until--measured-and-not-a-restriction) — this endpoint answers a different question, "is polling itself working," not "is the provider account restricted"); `providers` breaks the same signals down per provider/kind pair actually polled, which the `kinds` aggregate cannot do — with two configured, one failing every list while the other succeeds still leaves the kind looking healthy, because the healthy one keeps the timestamp moving. Added alongside `kinds` rather than replacing it, so existing monitors keep working. `listing_anomalous_since` is present only while that provider/kind's listing is being **disbelieved** by the mass-vanish guard — it came back successful, but empty enough that acting on it would flag every tracked download as gone. This is the one state worth alerting on that nothing else here reveals: lists are succeeding and there's no rate limit, yet nothing is reconciling. It clears either when the listing recovers or, after a grace period, when the guard concludes the listing was right all along — see [Providers](providers.md#mass-vanish-circuit-breaker); `rate_limited_until` mirrors the same per-kind backoff the importer's logs already show; `error_count` is how many downloads of that kind currently sit in local `error` state. Distinct from `GET /api/v1/settings/account`'s `cooldown_until` (the provider's own account state) and `GET /api/v1/providers` (what's configured) — see [Providers](providers.md#status-monitoring-get-apiv1status) . Also reports `goroutines` — `runtime.NumGoroutine()` at request time, which is the one number that reliably exposes a leak in a Go service: memory can sit flat while goroutines accumulate against a wedged provider call. A count that climbs and never falls is the signal. Deliberately a single gauge rather than mounting `net/http/pprof`, which would expose full stacks and heap contents on a service holding provider credentials|
| `GET` | `/api/v1/downloads` | Every download — torrent, usenet, or web download — most recently added first. Optional `?added_via=arr\|manual` scopes to just the web UI's Managed or Manual tab (see [Providers](providers.md#managed-vs-manual)); omitted or unrecognized returns everything |
| `POST` | `/api/v1/downloads/torrent` | Adds a torrent directly — `multipart/form-data` with either `magnet` or an uploaded `file` (a `.torrent`), plus optional `category` and `added_via` (admin-only, see below). Returns the created download, 201 (or 200 if the provider deduped it to one already tracked — see below) . `magnet` also accepts a **bare infohash** — 40 hex characters for v1, 64 for v2, or the 32-character base32 spelling of a v1 hash (uppercase), which is converted to hex — wrapped into a magnet URI before it reaches a provider. A hash on its own is what an indexer or another client often shows you, and `GET .../torrent/info` already previewed one directly, so previewing by hash worked while adding the same hash was refused by the provider as an invalid magnet|
| `POST` | `/api/v1/downloads/usenet` | Adds an NZB directly — `multipart/form-data` with either `url` or an uploaded `file` (a `.nzb`), plus optional `category` and `added_via`. Same response shape/status codes as the torrent endpoint. Premiumize can refuse an NZB it has had before, which answers `502` unless a copy is still listed (see [Providers](providers.md#premiumize-internaldebridpremiumize)) |
| `POST` | `/api/v1/downloads/webdl` | Adds a direct hoster link (Mega, 1Fichier, Mediafire, and the rest of the provider's own hoster list — see [Providers](providers.md#web-downloads)) — `application/x-www-form-urlencoded` body with `link` (required) and optional `category`/`added_via`. Link-only, no file-upload variant. Same response shape/status codes as the other two add endpoints. A [folder link](#folder-links) can add several downloads |
| `GET` | `/api/v1/downloads/{id}` | One download's detail plus its file list — backs the web UI's per-download detail view. Files are queried live from the provider on every call, not cached locally (see below) |
| `GET` | `/api/v1/downloads/{id}/files/{fileId}/link` | Resolves a direct, provider-hosted download URL for one file — `fileId` is a file's `provider_file_id` from the download's `files` array. Fresh on every call, not cached; the URL is the provider's own CDN link, good for a browser to download straight from (no `Authorization` header needed for that second request — it's not one of ours). `503` if the relevant provider isn't configured; `502` for any other provider-side failure |
| `GET` | `/api/v1/downloads/{id}/zip-link` | Same idea, but one URL for every file at once, zipped provider-side — an explicit opt-in for a single archive instead of downloading files individually (see [Direct file downloads](#direct-file-downloads)). Same error shape as the per-file endpoint above |
| `DELETE` | `/api/v1/downloads/{id}?deleteFiles=true` | Deletes a download — provider call is best-effort, the local row is always cleaned up even if the provider call fails (matches the behavior already proven against a real upstream error, see ROADMAP.md Phase 1). `deleteFiles=true` also removes the download's local files, if any (see [Local file deletion](providers.md#local-file-deletion) — a real gap until this was fixed: the provider call alone never touched local disk) |
| `POST` | `/api/v1/downloads/{id}/retry` | Re-runs the **local fetch** for a download, resetting it to `provider_completed`. Valid for `error`, `ready_for_import` and `provider_completed`; refused with `409` for `queued`/`downloading`, since forcing a row the provider hasn't finished into `provider_completed` would have the importer fetch something that doesn't exist yet. Deliberately wider than `error` alone: a download can be wrong without having given up — a `ready_for_import` row whose files never landed being the case that motivated it — and delete-and-re-add is a poor only-answer to that|
| `POST` | `/api/v1/downloads/{id}/readd` | Stronger sibling of `retry`, for when the *original* provider-side download is gone (e.g. expired from the provider's own list) rather than a transient fetch failure. Resubmits the download's stored original magnet/NZB URL/hoster link to the provider as a brand new add — a torrent's is always a magnet reconstructed from just its hash, so this works regardless of whether it was originally added by magnet or `.torrent` file upload — or, for a usenet download added via an uploaded `.nzb` file rather than a URL, the stored file bytes instead — then points the local row at the new `provider_download_id` (best-effort delete of the old one first). Works for any `protocol`/`added_via`, not just Managed torrents — see `has_source` below and [Providers](providers.md#re-add-for-a-discovered-download). `400` if nothing is stored to resubmit (a discovered download the provider no longer knows the source of, or a webdl added via a link the provider never recorded); `409` if not in `error` state, or if the fresh add happens to dedupe back to a different already-tracked download |
| `GET` | `/api/v1/downloads/{torrent,usenet,webdl}/check-cached` | Asks the provider whether something is already cached **before** adding it — `?magnet=`/`?hash=` for torrent, `?url=` for usenet, `?link=` for webdl. See [Cached & metadata previews](#cached--metadata-previews) |
| `GET` | `/api/v1/downloads/torrent/info` | Metadata preview for a magnet or hash without adding it — name, size, file list. Asks the **default** provider, and only that one. A lookup discloses the hash to whichever service answers it, so crossing providers would leak a hash aimed at one provider to another — and unlike the add fallbacks, which prevent a download failing and surface visibly under whoever accepted it, this only saves a preview panel. A provider with no preview feature says so plainly, and there is deliberately no way to name a different one: a preview a provider can't give is a preview you don't get. See [Cached & metadata previews](#cached--metadata-previews) |
| `GET` | `/api/v1/settings/providers` | Every *registered* provider: `[{"name", "type", "configured", "torrent_capable", "usenet_capable", "webdl_capable", "torrent_enabled", "usenet_enabled", "webdl_enabled", "default"}]` — never the actual key, only whether one is set. `*_capable` is what the provider's **service** can do at all; `*_enabled` is whether it is switched on here (always `false` when the matching `*_capable` is). The two are separate so a client can tell "this service has no usenet" from "usenet is turned off" — see `PUT .../kinds` above. `type` is which implementation the entry uses, equal to `name` for a first account and different when one service holds several, which is what lets the UI offer "another TorBox account" from TorBox's own card without asking which service it is. Includes providers holding no credentials yet, since this is the surface you configure them from; contrast `GET /api/v1/providers`, which answers "what can I use right now" and omits them |
| `PUT` | `/api/v1/settings/providers/{name}` | Body `{"api_key": "..."}` — applies a key to that provider immediately (no restart) and persists it. An **empty** `api_key` clears the provider's credentials rather than being rejected: that's how a provider is switched off without hand-editing `config.yaml`, and it stays registered so it can be configured again later. Clearing a key empties it **in place** rather than removing the entry, so everything else the entry holds — its `type`, and any `disabled_kinds` — survives, including across a restart. Deleting an entry outright is what `DELETE .../providers/{name}` is for. `404` for a provider this build doesn't know about, so a typo is visible instead of looking like it worked |
| `POST` | `/api/v1/settings/providers` | Body `{"name": "...", "type": "...", "api_key": "..."}` — registers a new provider entry live and persists it, no restart. `api_key` is optional (adding the entry and pasting its key can reasonably be two steps). An omitted `type` means "same as the name". The name/type split is what allows **two accounts on one service**: entries `torbox` and `torbox-work` both of type `torbox` are independent providers, each with its own credentials, listing cache and rate-limit backoff. `400` for an empty name or an unknown type, `409` if that name already exists. `201` on success |
| `POST` | `/api/v1/settings/providers/{name}/reset` | Returns one provider to how it looks before anything is configured: credentials cleared, every kind its service supports switched back on. The **entry is kept**, so the provider stays listed and can be set up again — including a second account's `type`, which lives nowhere else. Deliberately leaves `default_provider` alone: which provider new downloads go to is a decision about the instance, not a property of the provider being tidied. `204` on success.

Use this rather than `DELETE` for a provider this build knows about, where deleting is a slight lie — the entry goes, but the provider is rebuilt from the known list on the next start and comes back unconfigured. `DELETE` remains the honest answer for a second account, which really can be removed because nothing recreates it. The web UI offers exactly that split |
| `DELETE` | `/api/v1/settings/providers/{name}` | Removes a provider entry and its credentials, live. Downloads already tracked against it are deliberately **left alone** — they are records of real things, and removing a provider is a configuration change, not an instruction to discard history; they simply stop resolving to a provider. If the removed entry was the default, the default moves to whatever is registered first, so an add immediately afterwards still resolves somewhere. `404` for an unknown name, `204` on success.

Removing a provider *type* from the build is a different thing again, and is covered in [Providers](providers.md#removing-a-provider) — downloads tracked against it stay listed and deletable, but their provider-side copies can no longer be reached. For a provider this build knows about, prefer `POST .../reset` above: deleting one only clears it until the next start, when it is rebuilt from the known list and reappears unconfigured. Deleting is the right verb for a **second account**, which exists solely in its config entry and really is gone — the web UI offers exactly that split, and labels the second-account button "Remove account" |
| `GET` | `/api/v1/settings/provider-types` | `["alldebrid", "premiumize", "torbox"]` — the provider implementations this build can construct, for the "add an account" flow. A provider's *name* is free text; its **type** is not, and must come from this list |
| `GET` | `/api/v1/settings/providers/{name}/account` | That one provider's own account status — same shape as `/api/v1/settings/account` below. Per provider rather than one call for the instance, because each account has its own plan and its own restrictions: showing one provider's cooldown under a heading that could mean either would be worse than showing nothing. Always `200` with `available: false` on failure — a provider being unreachable is a state to display, not an error to handle. `404` only for a name that isn't registered at all |
| `PUT` | `/api/v1/settings/providers/default` | Body `{"provider": "..."}` — which provider a new download goes to when the add doesn't name one, and what both compat shims always use. `404` for an unknown name. Deliberately allows naming a provider with no key yet: setting the default before pasting its key is a reasonable order to work in |
| `PUT` | `/api/v1/settings/providers/{name}/kinds` | Body `{"torrent": bool, "usenet": bool, "webdl": bool}` — switches which kinds this provider handles, live and persisted. Fields are optional and **only the kinds present are changed**: an omitted kind keeps its current setting rather than being read as `false`, so a client that knows about torrents but not web downloads can't silently switch web downloads off. A disabled kind stops being registered entirely, so it also stops being polled. Enabling a kind the provider's service doesn't have is refused with `400` rather than accepted and ignored. `204` on success |
| `POST` | `/api/v1/settings/providers/{name}/test` | A real, live connectivity and auth check against that provider with its currently configured key — not just "is a key set". Always `200`: a failed check is reported in the body as `{"ok": false, "error": "..."}`. `404` for an unknown provider |
| `GET` | `/api/v1/settings/general` | AcerviNode's own current configuration, including its own `api_key` in plaintext — see [Auth](#auth) for why that's not a secrecy problem here |
| `PUT` | `/api/v1/settings/general` | Body: `port`, `data_dir`, `download_dir`, `log_level`, `import_interval_seconds`, `import_max_retries`, `max_concurrent_downloads`, `import_fetch_timeout_seconds`, `cleanup_after_days`, `cleanup_error_after_days`, `stuck_download_timeout_minutes`, `min_fetch_file_size_bytes`, `max_fetch_file_size_bytes`, `include_file_regex`, `exclude_file_regex`, `skip_sample_files`, `backup_interval_hours`, `backup_keep`, `managed_add_delete_after_fetch`, `managed_add_keep_files`, `base32_infohashes`, `decode_base64_links`, `download_dir_mode`, `fast_poll_interval_seconds`, `provider_request_timeout_seconds`, `tls_enabled`, `tls_port`, `tls_cert_file`, `tls_key_file` (**all required — this replaces the whole set rather than patching it**; a field you leave out is read as its zero value and *overwrites* what was there, which for `backup_interval_hours` means switching scheduled backups off and for the filters means clearing them. Read the current values with `GET` first, change what you want, send the lot back — which is what the web UI does). Everything except `port`, `data_dir`, `tls_enabled`, `tls_port`, `tls_cert_file` and `tls_key_file` applies immediately; those six are persisted but only take effect after a restart. Returns `{"restart_required": bool}` reflecting whether any of those six changed. Rejected (400) if any value fails the same validation `config.Load` applies at startup. `data_dir`/`tls_cert_file`/`tls_key_file` are part of the contract here (the web UI must still send their current, unchanged values), but the UI itself only shows `data_dir` read-only and doesn't surface the cert/key fields at all — see [Configuration](configuration.md) for why |
| `POST` | `/api/v1/settings/api-key/regenerate` | Replaces AcerviNode's own API key with a fresh random one. Takes effect immediately (every route, both compat shims included) and is persisted to `config.yaml`. Returns `{"api_key": "..."}` — the caller must switch to it right away, since the key it just authenticated with is now invalid everywhere, including for this same request's own credentials going forward |
| `GET` | `/api/v1/settings/categories` | `{"torrent": [...], "usenet": [...], "paths": {"category": "override-dir", ...}}` — every category name each compat shim currently knows about (populated reactively as *arr apps declare them), plus any per-category save-path overrides currently set |
| `POST` | `/api/v1/settings/categories` | Body `{"protocol": "torrent"\|"usenet", "name": "..."}` — manually registers a category, the same way an *arr app declaring one does. Not exposed in the web UI (a save-path override can be set for any category name directly, with no need to pre-declare it — see `PUT .../categories/path` below) but still available directly |
| `PUT` | `/api/v1/settings/categories/path` | Body `{"category": "...", "path": "..."}` — sets category's override destination directory, used by Completed Download Handling instead of `download_dir`/`<category>` (see [Configuration](configuration.md#categories-and-save-paths)). An empty `path` clears a previously set override but leaves the category itself registered. Takes effect immediately (no restart) and is persisted to `config.yaml`. 400 if `category` is empty |
| `DELETE` | `/api/v1/settings/categories/{category}` | Forgets a category entirely — its path override (if any) and its registration with both compat shims — unlike an empty `PUT .../path`, which only clears the override. If an *arr app is still actively configured with it, it simply reappears the next time it's declared again (a `createCategory` call, or an add using it), the same as it would against a real qBittorrent/SABnzbd install. Every well-known *arr-app default category (see [SABnzbd API](sabnzbd-api.md#categories)) is deletable the same way — it's registered exactly as if a user had added it by hand, not specially protected. |
| `GET` | `/api/v1/settings/backups` | The database snapshots currently on disk, newest first: `[{"name": "acervinode-20260824-001259.db", "size_bytes": N, "taken_at": "..."}]`. Names and sizes only — this endpoint deliberately never serves a snapshot's **contents**. The config half of a snapshot holds every provider API key, the AcerviNode API key and every login account's password hash, so handing one over an API would be a far larger disclosure than any other endpoint here makes. Copy snapshots off the box with the tools you'd use for any other file. `taken_at` is read back out of the filename rather than the file's mtime, which a copy or a restore rewrites. Admin only |
| `POST` | `/api/v1/settings/backups` | Takes a snapshot immediately and prunes to `backup_keep`, returning `201` with `{"name": "..."}`. Identical to what the scheduler runs, so both produce the same result. Written with SQLite's `VACUUM INTO`, which is consistent against a live database and produces a self-contained, already-compacted file with no `-wal`/`-shm` alongside it. Refuses rather than overwrites if a file of that name already exists. Admin only |
| `DELETE` | `/api/v1/settings/backups/{name}` | Removes one snapshot **and the config copy beside it** — the pair goes together, exactly as pruning removes it. `204` on success, `404` if there is no such snapshot, and `400` for a name this instance never wrote. That last one is not a formality: the name arrives as a URL path segment, so it is validated against the exact `acervinode-<stamp>.db` shape — the timestamp has to parse — and rejected before anything touches the filesystem. Deleting is offered where restoring is not, and the asymmetry is deliberate: removing a snapshot from a browser is tidying, putting one back is a decision that deserves a shell. Admin only |
| `POST` | `/api/v1/settings/backups/{name}/restore` | Puts a snapshot back. Returns **202**, not 200: SQLite will not have its file swapped under an open connection, so the snapshot is staged and AcerviNode restarts to apply it before anything opens the database. The client sees the response, then the connection drop. The database it replaced is kept as `acervinode.db.pre-restore` rather than discarded. **Only the database half is restored** — the config half holds the API key and every login, so replacing it would sign out the session that asked and invalidate the credential the request authenticated with; that stays a shell job, and the snapshot's `.yaml` is on disk for it. Same name validation as `DELETE`. Admin only |
| `GET` | `/api/v1/settings/account` | The **default** provider's own account status — with several configured, use `/api/v1/settings/providers/{name}/account` above to ask about a specific one. Kept because it predates multi-provider support and still answers the common single-provider case (plan tier, subscription state, premium expiry, lifetime bytes downloaded) — a live call, not a cached snapshot. Always HTTP 200: `{"available": false, "error": "..."}` if nothing's configured yet or the provider doesn't support this; `{"available": true, "plan_name": "...", "is_subscribed": bool, "premium_expires_at": "...", "total_bytes_downloaded": N, "cooldown_until"?: "..."}` otherwise. `cooldown_until` is TorBox-specific, undocumented by TorBox itself, and only present when set — see [Providers](providers.md#cooldown_until--measured-and-not-a-restriction) for what it means and how it was found. See [Providers](providers.md#accountprovider) |
| `GET` | `/api/v1/auth/status` | Unauthenticated. `{"auth_enabled": bool, "authenticated": bool, "username"?: "...", "role"?: "admin"\|"member"}` — what the web UI checks to choose between the login form and the dashboard (the setup wizard is `GET /api/v1/setup/status`'s call). There is no API-key way in: the old API-key prompt was removed when login became mandatory |
| `POST` | `/api/v1/auth/login` | Unauthenticated. Body `{"username": "...", "password": "..."}` — sets the session cookie on success. `400` if no login accounts exist at all; `401` for a wrong username/password (deliberately slowed by ~500ms and logged, same either way, so a failure doesn't reveal whether the username existed) |
| `POST` | `/api/v1/auth/logout` | Unauthenticated by nature (safe to call with no session). Revokes the current session and clears the cookie. `204` |
| `GET` | `/api/v1/setup/status` | Unauthenticated. `{"needed": bool}` — whether this instance is claimable by its first visitor — simply, whether no login account exists yet. A configured provider does **not** close the window: login is mandatory and there's no API-key-only way into the web UI, so an instance with a provider key but no account is still a fresh install rather than an upgrade case to special-case around. See [Providers](providers.md#auth-login-accounts-and-roles)) |
| `POST` | `/api/v1/setup` | Unauthenticated, but refused (`403`) once the instance is no longer fresh. Body `{"username": "...", "password": "..."}` (password ≥ 8 characters) — creates the first (always admin, always the protected Default) login account and signs the browser in, in one step. No API key involved |
| `GET` | `/api/v1/settings/users` | Admin-only. `{"users": [{"username": "...", "role": "admin"\|"member", "default": bool}, ...]}` — never a password hash |
| `POST` | `/api/v1/settings/users` | Admin-only. Body `{"username": "...", "password": "...", "role": "admin"\|"member"}` (password ≥ 8 characters) — creates an additional login account. Returns the updated user list |
| `DELETE` | `/api/v1/settings/users/{username}` | Admin-only. Deletes a login account and ends its active sessions immediately. `400` for the protected Default account — promote a replacement via `.../default` first |
| `PUT` | `/api/v1/settings/users/{username}/role` | Admin-only. Body `{"role": "admin"\|"member"}` — promotes/demotes an account and ends its active sessions (so a demoted account can't keep using an admin session it already holds). `400` for the Default account, which can't be demoted |
| `POST` | `/api/v1/settings/users/{username}/default` | Admin-only. Promotes an account to the protected Default (and to admin, in the same step) |
| `PUT` | `/api/v1/settings/users/{username}/password` | **Not** admin-only — any signed-in account may change its own password. Changing someone *else's* password still requires admin. Body `{"password": "..."}` (≥ 8 characters). Ends the account's other sessions (the browser making the change keeps its own) |
| `POST` | `/api/v1/settings/system/restart` | Admin-only. Gracefully shuts down and exits so a restart-required setting already saved to `config.yaml` takes effect on the next start — see [Providers](providers.md#tls-self-signed-https). Returns `{"restarting": true, "supervised": bool}` before the process actually exits; `supervised` reflects whether systemd (or another supervisor setting `INVOCATION_ID`) is watching this process — `false` means nothing will automatically bring it back |
| `POST` | `/api/v1/settings/tls/regenerate` | Admin-only. Forces a fresh self-signed TLS certificate, discarding the current one — the fix when its SANs no longer match how the instance is reached. Requires a restart afterward to load it. `400` if a `tls_cert_file`/`tls_key_file` override is configured. Returns `{"restart_required": true}` |

## Download JSON shape

`cached_at` and `provider_cached_at` answer different questions and are easy
to confuse. `cached_at` is when **AcerviNode** first saw this row
provider-complete — a fact about your download. `provider_cached_at` is when
the **provider** cached that content, which is a fact about the content and
frequently long before you added it: TorBox reports dates set by whoever's
download first populated its cache (measured live at a month before the add).
`provider_cached_at` is absent for a provider with no cache concept —
AllDebrid unlocks links rather than caching and reports nothing resembling
it. They were previously shown under one "Cached" label, which read as the
provider's date and was not.

```json
{
  "id": "a1b2c3d4-...",
  "provider": "torbox",
  "protocol": "torrent",
  "hash": "dd8255ec...",
  "name": "Big Buck Bunny",
  "category": "tv-sonarr",
  "save_path": "/downloads/tv-sonarr/Big Buck Bunny",
  "size_bytes": 276445467,
  "state": "ready_for_import",
  "progress": 1,
  "added_at": "2026-07-27T05:15:00Z",
  "updated_at": "2026-07-27T05:16:17Z",
  "completed_at": "2026-07-27T05:16:17Z",
  "cached_at": "2026-07-27T05:15:03Z",
  "provider_cached_at": "2026-06-14T22:41:09Z",
  "added_via": "arr",
  "has_source": true,
  "eta_seconds": 754,
  "seeders": 3,
  "leechers": 1,
  "download_speed_bytes": 191117,
  "phase": "",
  "airlocked": false
}
```

Two fields are omitted when empty rather than sent null: `provider_cached_at`
(absent for a provider that reports no cache date of its own) and
`error_message` (present only on a download in `error`, carrying the reason —
`"no longer found in the provider's account"`, a provider's own failure text,
and so on).

The reason is recorded whenever a row *enters* `error`, insert included: a
download discovered already failed in the provider account, or one the provider
accepts and immediately reports as failed, carries its explanation from the
moment the row exists. That distinction matters because nothing fills it in
afterwards — a refresh only updates rows the provider still lists, and
missing-detection skips a row that is already in `error`.

```json
{
  "state": "error",
  "error_message": "no longer found in the provider's account"
}
```

`state` is AcerviNode's own vocabulary (`queued`, `downloading`,
`provider_completed`, `ready_for_import`, `error`) — never either compat shim's
own state strings (qBittorrent's `downloading`/`uploading`/etc., or SABnzbd's
`Queued`/`Downloading`/etc.). `protocol` (`torrent`, `usenet`, or `webdl`) is
which debrid service this download belongs to — internally this is
`database.Kind`; it's named `protocol` here because that reads better to API
consumers than the Go-internal name (`Kind` avoids a clash with Go's own `type`
keyword, and matches the standard library's own `reflect.Kind` naming
convention for "which variant of a thing this is"). `webdl` has no *arr-facing
compat shim behind it at all (see [Providers](providers.md#webdownloadprovider)),
so a `webdl` row is `added_via: "manual"` unless an admin adds it as Managed
through `POST /api/v1/downloads/webdl`. `id` is AcerviNode's own
identifier,
not the provider's — use it for `/downloads/{id}` calls, not `hash` or a
provider ID.

`progress` reports internal/importer's own live local-transfer progress
while `state` is `provider_completed` (files being fetched to local disk),
not the provider's own download progress — which is already `1` by that
point, since the provider itself is done. Falls back to the persisted
value once nothing's currently being fetched (e.g. right before a fetch
starts, or after one fails and is awaiting retry) — see
[Providers](providers.md#live-fetch-progress).

`cached_at` is set once, the first time this download is observed as
`provider_completed` — the provider itself is done, regardless of whether
files have been fetched to local disk yet. Distinct from `completed_at`,
which only fires once files are actually on disk: a Manual download that's
cached but never fetched has `cached_at` set and `completed_at` omitted
forever. Omitted (not `null`) until that first observation; cleared by
`POST .../readd` (a new provider-side download hasn't been observed cached
yet, whatever the old one's was).

Found live: "first observed as `provider_completed`" has two different
paths — a row that *transitions* into that state (`UpdateDownloadStatus`
sets `cached_at` there) and a row that's *born* there (TorBox's common
instant-cache case: already cached the instant it's added, so its very
first status ever is already "done" — no transition ever happens).
`InsertDownload` only started handling the second case recently; every row
inserted before that fix shipped stayed permanently `cached_at: null` no
matter how long it sat at `provider_completed`, since nothing ever revisits
a row whose state/progress/size/error genuinely never change again. A
one-time migration backfilled every such existing row from its `added_at`
— the closest true answer available, since a row born already cached was,
definitionally, cached at or before the moment it was added.

`retry_count` and `next_retry_at` are omitted entirely (not just zero/null) until
a download has failed at least once — see
[Providers](providers.md#completed-download-handling-internalimporter) for what sets them.
`added_via` (`arr` or `manual`) is permanent from the moment a download is
added — see [Providers](providers.md#managed-vs-manual) for what it means and
how a `manual` download can also show up without ever being added through
AcerviNode at all.

`has_source` reports whether `POST .../readd` could actually resubmit this
download if it's in `error` state — true for a link-based add (magnet/NZB
URL/hoster link, including one backfilled after the fact for a *discovered*
download, if the provider still knows it — see
[Providers](providers.md#re-add-for-a-discovered-download)) or a usenet
download added via an uploaded `.nzb` file (the raw bytes are stored for
exactly this — see
[Providers](providers.md#re-add-for-a-file-uploaded-nzb-not-discovered)).
A torrent gets a magnet rebuilt from its hash once the provider has reported
it, however it was added, so one added as a `.torrent` file reads `false` only
until the first poll. False for a discovered download with nothing known. (Web
downloads have no file-upload path.) The web UI's Re-add button is gated on
this rather than `added_via`, since it works for Managed and Manual alike.
`eta_seconds`/`seeders`/`leechers`/`download_speed_bytes`/`phase`/
`airlocked` are fast-moving, provider-reported fields deliberately never
persisted to the database — read from an in-memory cache (`database.DB.LiveStatus`) populated
as a side effect of `internal/importer`'s bulk or fast poll, not a
synchronous provider call this endpoint makes itself. Zero
(and `phase` empty) whenever nothing's polled this download yet, or for a
provider/kind with no such concept — `seeders`/`leechers`/
`download_speed_bytes` are torrent-only. `phase` names a provider-side stage
after the transfer: usenet post-processing (`"verifying"`/`"repairing"`/
`"extracting"`/`"processing"` — see
[Providers](providers.md#usenet-post-processing-states)), or `"processing"`
for Premiumize's upload of any finished download into its cloud storage; `""`
for a plain transfer. `airlocked`
reports whether the provider is keeping this download in permanent storage,
exempt from the retention policy that would otherwise eventually remove it
(TorBox calls this AirLock); it is set from the provider's own side, never
by AcerviNode, and reads `false` until this download has been polled once.
Same "0 might mean unknown, not necessarily zero" tradeoff both compat shims already
accept for their own equivalent fields.

`GET /api/v1/downloads/{id}` additionally embeds a `files` array
(`[{"path": "...", "size_bytes": ..., "provider_file_id": "..."}]`), which the
list endpoint omits since it would mean an extra provider query per row for
something the table view doesn't show. `provider_file_id` is what
`.../files/{fileId}/link` needs to resolve a direct download URL for that
specific file — see [Direct file downloads](#direct-file-downloads) below. This is a
live query against the provider on every call, not a local cache — a queued
or still-processing download simply has an empty `files` array, not an error.

An empty `files` array can mean two different things, and `files_error`
(present only when the live query actually failed, omitted entirely
otherwise) is what tells them apart: absent means "not processed yet, ask
again later"; present means the provider query itself failed — e.g. the
provider genuinely no longer has this download at all, which is a real,
observed case for a Manual/discovered download (deleted directly through the
provider's own site — nothing else ever detects this for a Manual download,
since it's never in `internal/importer`'s fetch-retry path, which is the
only other place a "provider forgot about this" error would normally
surface). The web UI shows `files_error` directly instead of a generic
"no files yet" when present.

## Adding downloads directly

Every add endpoint accepts **either** `multipart/form-data` or
`application/x-www-form-urlencoded`. Torrent and usenet need multipart for
their file-upload variants (`.torrent`, `.nzb`), but a magnet or URL can be
sent either way, and web downloads take both despite having no file variant.
They used to disagree — each accepted exactly one encoding and rejected the
other with a `400`.

The three endpoints stay separate on the wire, but the web UI no longer asks
which one you want: its add form takes a single input and works out the kind
itself — a `magnet:` scheme, a bare infohash, a `.torrent`/`.nzb` path, or an
uploaded file's leading bytes. An ordinary `https://` URL is assumed to be a
web download and shown as an assumption, because an indexer API URL and a
hoster link are genuinely indistinguishable without fetching them. That is
purely a client-side convenience deciding which endpoint to call; nothing
about these endpoints changed, and an API caller still picks one directly.

The form also unwraps nested base64 before deciding: paste a link that has
been base64'd, and it decodes in place — repeatedly, if it was encoded more
than once — until it reaches a magnet, infohash or URL. Both standard base64
and the URL-safe alphabet are handled, up to ten layers.

A decode is only kept if it *lands* on one of those three. That rule is not
caution for its own sake: a bare infohash is itself valid base64 — forty hex
characters, correct alphabet, length divisible by four — and decodes cleanly
into binary noise, so a decoder that accepted decodes on their own merit
would silently destroy one. Requiring the result to be recognisable means a
decode has to be going somewhere before it is taken.

The input has to be *complete* base64 for any of this to happen. A partial
paste — text copied out of a truncated terminal line, say — is not valid
base64, fails the length check, and is left in the field exactly as pasted
rather than being half-decoded into something worse.

Base64 unwrapping can be switched off entirely with `decode_base64_links`
(on by default), for anyone who would rather nothing they paste is rewritten.
It is a browser-side convenience only — nothing on the server or at a provider
base64-decodes an add either way.

Percent-encoding is peeled the same way, and keeps working even with base64
switched off: an escape only turns a link back into the link it already was.
It can be mixed with base64 in the same paste or stacked on top of it: `https%3A%2F%2Fhost%2Ffile.zip` is what a
link looks like when it has been copied out of a redirect or tracking URL.

This is safe only because anything already usable is returned *before* the
decoder is consulted. An ordinary URL carrying a legitimate escape is never
touched — which matters more than it first appears: `%2F` is an encoded slash
and is **not** the same character as a path separator, so decoding it would
produce a different URL that still looks perfectly valid. That rule is what
prevents it, and there is a test pinning exactly that.

The transformation is shown, not silent, and one click restores what was
pasted, which then stays restored rather than being decoded straight back.
Again this is the web UI only; the endpoints receive whatever the caller
sends.

### Folder links

A **Mega folder link added to Premiumize** is imported whole: one download,
named after the folder and laid out exactly as on Mega, in Premiumize's cloud
and on disk. Its detail view lists the files with their paths, and its zip
link gives the whole tree. See
[Providers](providers.md#mega-folder-imports).

Any other folder link a provider answers with the links inside it adds
**one download per file**, each with its own progress and Re-add, all with the request's
category and Managed settings, on the provider that listed them.

The response is `201` with the first download, plus `container_added` and, if
anything was left out, `container_failed` and `container_error`. One failing
link does not stop the rest; a rate limit does. Sending the folder link again
keeps what is already there and retries the rest. If nothing could be added
the first failure is returned as an ordinary error. A folder of more than 100
files is refused with `400` and nothing is added. A folder inside a folder
is not followed and counts as a failure.

### Batches

The same field takes a whole list. Paste one and it is cleaned to the links it
contains, one per line, and the box grows to show them; paste a single link and
nothing about the field changes. Detection is per item, so a magnet, an `.nzb`
link and a hoster link in the same paste each route to their own endpoint.

Cleaning splits on whitespace, which is safe by construction — a magnet
percent-encodes spaces, a URL cannot hold a raw one, base64 has no whitespace
and an infohash is hex. Prose therefore falls away on its own rather than being
matched against a list of things to strip: a word is simply a token that fails
to be, or to decode into, something recognisable. Bullets, numbering, email
quoting (`>`), markdown links and wrapping brackets are removed first. Each
surviving item is base64-decoded independently, so one line five layers deep
and another in clear text both come out right. Duplicates are dropped
case-insensitively, and a batch is capped at 100 items.

A single base64 blob that decodes to a whole list is expanded into a batch,
up to three levels of nesting.

The file picker takes multiple files the same way, each identified from its own
leading bytes rather than its name, so one upload can mix `.torrent` and `.nzb`.
Files that are neither are skipped and named, rather than blocking the rest.

**Batch file** is a third mode, for a file that *lists* downloads rather than
being one. It reads the file and adds its contents, so a `.txt` of links behaves
exactly like pasting them — prose, bullets, numbering, per-line base64 and
percent-encoding all handled identically, because it is the same extraction.

It only opens what it is meant to: a `.txt`, or a file with **no extension at
all**. That restriction is the point of the mode being separate — a batch file
gets opened and everything inside it queued, so "anything that might contain a
link" is the wrong bar. The list grows as formats are actually parsed;
jDownloader's `.crawljob` and `.dlc` are the obvious next entries. (Premiumize
itself unpacks a `.dlc` or `.rsdf` uploaded to it into the links inside — see
[Providers](providers.md#premiumize-internaldebridpremiumize) — but AcerviNode
does not accept either yet.)

Extensionless files are why the picker sets no `accept` filter in this mode —
"no extension" cannot be expressed in one — so the limit is enforced on the
filename after selection instead. Put a torrent in Batch file mode (or a list in
File(s) mode) and it says which mode to switch to rather than just refusing;
the same selection is re-judged when you switch, so nothing has to be picked
again.

Reading is content-based and defensive: strict UTF-8 decoding rejects binary
before anything looks for links in it, a UTF-8 BOM is handled, a UTF-16 file is
refused rather than half-read, and at most 512 KB is read. Links are deduped
and capped across all uploaded lists together, so several files cannot get past
the 100-item limit a single paste has.

**This adds no API surface.** A batch is N calls to the three endpoints above,
made by the browser, three at a time. On a provider 429 the remaining items are
abandoned rather than piled on, and reported as not attempted. A partial result
leaves the successes added, rewrites the box to hold only what failed, and
lists the reason per link — so a batch is never all-or-nothing and nothing has
to be hunted down a second time.

One limitation worth knowing: a URL hard-wrapped across lines by a plain-text
email client arrives as two broken tokens and both are dropped. Rejoining them
cannot be done safely — a magnet fragment plus a stray word still looks like a
magnet — so it is left alone.

### Link normalisation (server-side)

Unlike everything above, this is **not** a web-UI convenience — it runs in the
`webdl` handlers themselves, so a script or any other direct API call gets it
too. (Web downloads have no compat shim, so no \*arr app sends one.)

MEGA's pre-2020 links put the node handle and decryption key in the URL
fragment behind `!` markers. The modern form moved the handle into the path:

| Legacy | Normalised to |
| --- | --- |
| `https://mega.nz/#F!ID!KEY` | `https://mega.nz/folder/ID#KEY` |
| `https://mega.nz/#!ID!KEY` | `https://mega.nz/file/ID#KEY` |
| `https://mega.co.nz/...` | `https://mega.nz/...` |

Both forms open in a browser, because mega.nz's own front end rewrites the old
shape client-side. A debrid provider parses the URL instead of running that
JavaScript, and a parser reading the path finds nothing there — so the legacy
form has to be converted before it is handed over. The key is identical in both;
only the shape changes.

The `torrent` endpoint normalises too, but only when asked. A v1 infohash has
a base32 spelling (32 characters rather than 40) that older trackers still hand
out, and with `base32_infohashes` switched on it is converted to hex so the
same torrent pasted either way becomes one canonical magnet.

**Off by default.** Uppercase 32-character base32 is exactly the shape of a
TOTP secret, an API key or a share code, and nothing distinguishes them — so
with it on, pasting one of those is read as a torrent and attempted. The add
fails at the provider rather than fetching anything, but it is still an add
nobody intended. Turn it on only for a tracker that actually gives you base32
hashes.

This runs on **both** `POST /api/v1/downloads/webdl` and
`GET /api/v1/downloads/webdl/check-cached`, and has to: TorBox keys a web
download's cache entry on an MD5 of the link, so normalising one and not the
other would answer "is this cached?" about a string that never gets added.

One case is deliberately left alone. A legacy folder link may carry a third
segment naming a node inside the folder (`#F!ID!KEY!NODE`). The modern
equivalent is either `/folder/ID#KEY/file/NODE` or `/folder/ID#KEY/folder/NODE`
depending on what that node actually is, and nothing in the URL says which.
Guessing would silently point the download at the wrong thing; leaving it
untouched fails loudly with the provider's own error, which is the better of
the two. Premiumize is the exception: its Mega folder import reads the folder's
own listing, so it knows what the node is, and imports a subfolder whole or a
file on its own.

`POST /api/v1/downloads/torrent`, `POST /api/v1/downloads/usenet`, and
`POST /api/v1/downloads/webdl` let you add a download without going through
Sonarr/Radarr or faking being one against a compat shim — this is what the web
UI's "+ Add" button uses.

**These three take form bodies, not JSON** — `multipart/form-data` or
`application/x-www-form-urlencoded` — unlike every other `POST` in this API.
That is what allows `torrent` and `usenet` to accept a `.torrent`/`.nzb`
upload in the same request shape as a link. A JSON body is rejected with
`400 invalid request body`, which is easy to hit precisely because the rest
of the API is JSON:

```sh
# correct
curl -X POST http://localhost:7846/api/v1/downloads/torrent   -H "Authorization: Bearer $ACERVINODE_API_KEY"   -F 'magnet=magnet:?xt=urn:btih:...' -F 'provider=alldebrid'
```

Lands as `added_via: "manual"` by default (shown in
the Manual tab, never auto-fetched to local disk) — see
[Providers](providers.md#managed-vs-manual). An optional `category` field is
accepted by all three, but only has any effect on a Manual add if `added_via`
is also set — see below; on its own it's accepted but ignored, since category
has no meaning for a Manual download otherwise (see
[Providers](providers.md#managed-vs-manual) for why). The `webdl` endpoint is
genuinely link-only — it takes either encoding, but never a file — since no
provider's web-download service has a file-upload variant. Errors: `400` if neither a link
(`magnet`/`url`/`link`) nor a `file` is given (`webdl` only ever accepts
`link`, never a `file`), `503` if the relevant provider isn't configured yet,
`429` if the provider rate-limited the add (retryable — TorBox meters
`createtorrent` at 60/hour for *uncached* torrents, and counts limits per
API key across its servers, so anything else sharing the key draws from the
same bucket), `502` for any other provider-side failure (e.g. an invalid
magnet, an unsupported hoster, or a real upstream error).

**A web download whose file host the routed provider doesn't handle is
retried elsewhere.** Which hosts a service covers varies a lot, and on
AllDebrid varies by plan — a trial account covers five, against the
170 or so TorBox lists — so with several providers configured, a link one refuses is often one
another takes. When routing picked the provider itself, such an add now falls
through to the next configured web-download provider instead of failing with
a capable provider sitting unused. The response's `provider` field reports
which one actually accepted it.

Deliberately narrow, in two ways. Only an unsupported *host* is retried: any
other failure could mean the add partly landed, and re-sending it elsewhere
would risk a second copy. And a `provider` you named explicitly is never
swapped out — you asked for that account, and quietly using another would put
the download somewhere you didn't choose. If no configured provider handles
the host, the error is the routed provider's own explanation.

Torrents and usenet can't hit this: a magnet or an NZB isn't tied to a file
host.

**An add never routes to a provider with no credentials while a configured
one is available.** The default is resolvable whether or not it holds a key —
a provider stays registered with none precisely so one can be pasted in
without a restart — so routing used to stop at a default that could only
fail. Measured before changing it: with an unconfigured default and a
configured provider beside it, an add returned `503` and the working provider
was never tried.

The default itself is deliberately **not** repointed. It is a setting the
operator made, this is usually a temporary state they are halfway through
fixing, and everything resolves back on its own the moment a key is set —
with nothing to undo. The compensation is logged, and the provider card shows
the mismatch. Only applies when routing chose the provider; a `provider` you
named is answered as asked, including its failure.

**`provider` (optional): choose which configured provider gets the
download.** Names an entry from `GET /api/v1/providers`; omitted, the
download goes to the configured default (`default_provider` in
[Configuration](configuration.md); unset, the first provider alphabetically
that has an API key). A name that isn't configured is rejected with `400`
rather than quietly falling back — the caller asked for a specific account,
and silently using another would put the download somewhere they didn't
choose. Not admin-gated, unlike `added_via`: choosing between providers
already configured on this instance grants nothing a member couldn't
otherwise reach. Neither compat shim has an equivalent, since neither the
qBittorrent nor the SABnzbd protocol has a field to carry it — they always
use the default.

`POST /api/v1/downloads/{id}/readd` deliberately ignores this and always
resubmits to the provider the download already belongs to: sending a retry
elsewhere would silently migrate it, keeping the row's identity while its
files moved accounts.

**`added_via` (optional, admin-only): add straight into the Managed
pipeline.** Set to `"arr"` (any other value, or omitting it, keeps the
default `"manual"`) to have the new download behave exactly as if an *arr app
had added it — auto-fetched to `download_dir` (or `category`'s own override,
if one is set — see [Configuration](configuration.md#categories-and-save-paths))
by `internal/importer`, and shown in the Managed tab from then on. Requires
an admin session or the API key; a member requesting `"arr"` gets `403`
outright — the request is rejected before it ever reaches the provider, not
silently downgraded to Manual, since the web UI never sends this for a member
in the first place (the option isn't shown at all) and a script hitting the
endpoint directly deserves a clear error rather than a silent behavior
change. See [Providers](providers.md#managed-vs-manual).

Debrid providers dedupe by content: adding a magnet whose hash the provider
already has cached under an earlier add returns the *existing* tracked
download (`200`) instead of creating a duplicate row — the provider handed
back the same `torrent_id`/`usenetdownload_id` it gave out before, and
AcerviNode's schema has a uniqueness constraint on `(provider,
provider_download_id)` for exactly this reason. The existing row's original
category is kept; the new request's `category` is ignored in that case.

The add endpoints try `Status` on the just-added ID immediately, so the response
usually has the provider's real name/hash/size right away — same
provider-status-not-indexed-yet fallback (the magnet's name, the URL, or for a
`.torrent` file the torrent's own name, the filename only if it cannot be read)
as both compat shims already do on their own adds; see
[qBittorrent API](qbittorrent-api.md) and [SABnzbd API](sabnzbd-api.md).

## Cached & metadata previews

Three read-only, side-effect-free endpoints let the "+ Add" form show
whether something is worth adding *before* actually committing to it —
built on TorBox capabilities that existed at the client layer but were
never actually wired up anywhere until requested directly ("finish up
checkcached for all torrent/usenet/webdl. add torrent info because why
not"):

- `GET /api/v1/downloads/torrent/check-cached?magnet=...`
- `GET /api/v1/downloads/usenet/check-cached?url=...`
- `GET /api/v1/downloads/webdl/check-cached?link=...`

Premiumize can answer this for torrents only. For usenet and web downloads it
answers `unsupported`. It previews cached torrents only.

All three return `{"cached": true|false}`, with `"unsupported": true` added
when the provider has no way to say (`cached` is then `false` and means
nothing; the add form shows nothing). They report whether the provider already
has this content cached (instantly available) rather than needing a real
download. `magnet`/`url`/`link` match the corresponding add endpoint's own
field name exactly. For torrent, the hash checked is the magnet's own
`xt=urn:btih:` infohash; for usenet/webdl, per TorBox's own (undocumented
in practice — see [Providers](providers.md#cached--metadata-previews))
convention, it's an MD5 of the link itself, computed server-side — the
caller never needs to know this. `400` if the value given doesn't parse
into a checkable hash at all (e.g. a magnet with no `btih`), `503` if the
relevant provider isn't configured.

`GET /api/v1/downloads/torrent/info?magnet=...` (or `?hash=...` directly)
previews a torrent's metadata — name, size, seeders/peers, and full file
list — straight from the BitTorrent network, by hash alone, before it's
ever added to the account at all. Response shape:

```json
{
  "available": true,
  "name": "...",
  "hash": "...",
  "size_bytes": 123,
  "seeds": 10,
  "peers": 12,
  "files": [{"path": "...", "size_bytes": 456}]
}
```

`available: false` (with just an `error` string, everything else omitted)
covers both a torrent TorBox couldn't find enough peers for within its own
search window, and a configured provider that doesn't support this kind of
preview at all — routine either way, matching `GET
/api/v1/settings/account`'s own `available: false` convention, never a
hard error status the UI would need special handling for. No usenet/webdl
equivalent exists — TorBox has no by-link metadata-preview endpoint for
either.

## Direct file downloads

`GET /api/v1/downloads/{id}/files/{fileId}/link` resolves a direct,
provider-hosted URL for one file — for downloading straight through a
browser instead of (or in addition to) `internal/importer` fetching it to
AcerviNode's own local disk. It's the exact same call `internal/importer`
itself makes when fetching a file (see
[Providers](providers.md#completed-download-handling-internalimporter)) — AcerviNode doesn't
proxy, cache, or otherwise sit in the middle of the actual transfer, it just
hands back what the provider gave it. The web UI's detail view shows a
"Download" button per file once `provider_file_id` is available — only for
a Manual download, though; a Managed one is already being auto-fetched to
local disk, so the UI doesn't offer a redundant manual grab for it (see
[Providers](providers.md#managed-vs-manual)). The endpoint itself doesn't
care either way — it works for any download's id, this is purely a web UI
choice about which buttons to show.

**On TorBox, the returned URL contains your API key**, and there is no way
around it. TorBox authorizes a CDN download with a `token=<api key>` query
parameter on the URL itself — verified by stripping it, which gets a flat
`400 missing field 'token'` from the CDN. AcerviNode hands back what the
provider gave it, so the key travels with the link.

Premiumize's links are different: signed CDN URLs with no API key in them,
checked on per-file and zip links alike (2026-11-29). Whoever holds one can
still fetch that file, but not reach the account. AllDebrid's have not been
checked.

That has a consequence worth being deliberate about: these endpoints sit
under ordinary authentication, not admin, because browsing and grabbing a
Manual download's files on demand is exactly what a `member` account is for.
A member is refused everywhere else that could reveal a provider credential
(`GET /api/v1/settings/providers` returns `403` for them and never echoes a
key even for an admin) — but a file link is a credential in disguise, and
handing one over hands over the provider account behind it.

So: **with TorBox configured, giving someone a member account effectively
gives them your TorBox API key**, as soon as there is any TorBox download whose
files they can list. Treat member accounts as trusted with the provider
account, or don't create them.
**Why it is left this way, having been measured rather than assumed.** Two
things were checked directly against TorBox's CDN:

- It rejects `Authorization: Bearer` outright (`400`), so `?token=` is the
  only auth it accepts. No amount of rewriting the URL avoids carrying the
  key — the alternative isn't a safer link, it's no link.
- It fully supports Range (`206 Partial Content`, `accept-ranges: bytes`,
  correct `content-range` on a ~1GB file), so AcerviNode *could* proxy the
  transfer with seeking and resume intact. The machinery already exists:
  `internal/importer` fetches Managed downloads over HTTP exactly this way.

So proxying is viable, not impossible — it is declined on cost. It would put
AcerviNode in the middle of every byte, doubling bandwidth and giving up the
direct CDN connection, to protect a secret from accounts the operator chose
to create. The trade-off is stated here rather than hidden so it can be
revisited deliberately; the honest summary is that the member tier assumes
trust, and this is one of the places that assumption is load-bearing.

Two auth models meet at this boundary, deliberately: the `link` call itself
needs AcerviNode's own `Authorization: Bearer <api_key>` like every other
endpoint here, but the URL it returns is the provider's own — a plain
browser navigation to *that* URL needs no header at all. A raw `<a href>`
pointing straight at `.../link` wouldn't work (a browser navigation can't
attach a custom header), so a client has to `fetch` it first, then navigate
to the URL in the response.

`GET /api/v1/downloads/{id}/zip-link` is the "download everything" version
— one URL for the whole download, zipped provider-side, rather than
resolving and downloading each file separately. It's an explicit opt-in,
not the default: the Manual tab's per-row "Download all" button downloads
files individually (calling the per-file `link` endpoint once per file),
and `zip-link` is instead offered as a "Download all (zip)" button in the
detail view, for whoever wants one archive instead of several browser
downloads. Neither button appears for a Managed download — see above.
TorBox supports this via an
undocumented `zip_link=true` parameter on the same `requestdl` endpoint
(confirmed live, not found in any published docs — see
[Providers](providers.md#torbox-internaldebridtorbox)). Premiumize zips the
download's cloud folder with its own `zip/generate`, which for a Mega folder
import is the whole tree. AllDebrid has no zip at all.

## What's thin here (see [Providers](providers.md) for why)

Beyond adding and observing/managing what's tracked, this API stays thin —
there's no bulk operations, no pause/resume, no priority. Sonarr/Radarr never
call this API directly regardless (they only know the compat shims); this
surface is for the web UI and anyone scripting against AcerviNode directly.
