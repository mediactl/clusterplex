# The library is posted to cluster-plex, not pulled from clustarr's resources

**Status:** being built, 2026-12-02 (owner: "determine a method for managing those items
where clustarr posts to cluster-plex *instead* of cluster-plex pulling clustarr CRDs",
then, of the method below, "This is the idea - begin design + implementation"). "As
built" at the end says what exists.

## Intent

cluster-plex writes Plex's library rows itself: items, media files, video, audio and
subtitle tracks, subtitle files beside a file, skip markers, labels, ratings. Every input
of that comes from clustarr today by cluster-plex **reading clustarr**: a watch of Movies
and Series, and a reader of clustarr's own Postgres for MediaFiles and Episodes. That is
the circle: clustarr installs cluster-plex, and cluster-plex reaches back into clustarr's
resources, schema and guid rules.

The owner wants it turned round: **whoever owns the files posts them**. The first case is
the plain one: a file is transcoded, its video or audio tracks change, clustarr says so
and Plex's rows follow.

## What already holds

`plexproject.Projector` takes a self-contained input and keeps nothing of its own:

- `Apply(section, location, Change)` writes one file: the item chain, the folder, the
  media and part rows, the streams and markers, the sidecar subtitles, the labels. It
  stamps the media row (`cp:mediaFile`, `cp:seedKey`, `cp:itemKey`, `cp:seedVersion` in
  `media_items.extra_data`) and writes nothing for a row whose stamps are current.
- `Delete(section, uid)`, `ReconcileRatings(section, want)`, `Sweep`, `ReconcilePosters`.

So **Plex's own rows are the durable state** (owner: "We shouldn't need a new schema - all
of the fields are available in the plex db + metadata"). Everything that reads clustarr
sits in front of the projector, in `clustarrwatch`, `clustarrobj` and `clustarrlib`:
caching four kinds, resolving a file to its chain, and deciding guids by rules copied from
clustarr's provider.

## Goals

- A pusher posts what the projector consumes; the handlers call the projector as it is.
- No schema of cluster-plex's own, and no cache of the pusher's objects.
- A post is idempotent, and a pusher that was down, or a Plex database that was restored,
  is put right by one exchange, not by re-sending the library.
- The guid rules live in one place: the pusher, which is also the provider that answers
  them to Plex.
- A cutover that rewrites no stream and asks Plex for no refresh.

## Non-goals

- Collections, hub layouts and Live TV. They still read clustarr's resources and each
  turns round the same way, separately.
- A second pusher's coexistence: every stamped row of a provisioned section belongs to the
  one pusher.

## Approaches

1. **Post the projector's input** (chosen). The file document is `plexproject.Change`
   spelled as JSON, with the chain already resolved by the pusher.
2. **Post clustarr's objects as they are** and resolve in cluster-plex. Keeps the guid
   rules and the caches where they are; only the transport changes.
3. **A store of what was told** in a schema of cluster-plex's own. Built for ratings and
   removed the same day: Plex's rows already are that store.

## The API

On the manager's port, with `X-Plex-Token` (the server's own token, else one Plex accepts
for the library). The lease holder does the work; another pod forwards to it, as
`/api/v1/scan` does. The routes answer 409 unless `plex.clustarr.source` is `push`.

### `PUT /api/v1/library/files/{id}`

`id` is the pusher's id for the file (`[A-Za-z0-9-]`, at most 64): the `cp:mediaFile`
stamp. clustarr sends the MediaFile's UID, so every row it has today is found.

```json
{"version": "9f2c…",
 "path": "/data/media/movies/Heat (1995)/Heat.mkv",
 "sizeBytes": 123456, "probeHash": "ab12…",
 "mediaInfo": {"container": "mkv", "videoCodec": "hevc", "audio": [], "subtitles": []},
 "markers": {"result": "found", "segments": []},
 "sidecars": [],
 "items": [{"key": "", "originalLanguage": "en",
            "chain": [{"type": "movie", "id": "0b9c…", "guid": "plex://movie/5d77…",
                       "priorGuid": "tv.plex.agents.custom.x://movie/0b9c…",
                       "edition": "", "title": "Heat", "year": 1995, "index": 0,
                       "addedAt": "2026-10-01T00:00:00Z", "labels": ["heist"]}]}]}
```

- `version` is the pusher's digest of the whole document, opaque here. It is stamped as
  the row's `cp:seedKey`; a row stamped with it, on the same chain, is current.
- `path` is the pusher's path; `plex.clustarr.pathMappings` maps it and the longest
  library location that covers it names the section.
- `mediaInfo`, `markers` and `sidecars` are the shapes `plexseed.Input` reads today.
- `items` are the items the file is on: one, or several for a file holding several
  episodes, each beyond the first with its `key` (the row is stamped `id#key`). `chain` is
  top down: the movie, or the show, the season and the episode. `guid` is what the
  provider answers for the node and `priorGuid` the other form a row may still carry.

It applies each item with `Projector.Apply`, then removes the file's rows that are no
longer its own: a covered episode it dropped, and its rows in any other section (a file
moved between libraries). Answers `{"applied": n, "section": "1"}`. 422 when no mapping or
no provisioned library covers the path.

### `DELETE /api/v1/library/files/{id}`

Removes the file's rows from every provisioned section (`Projector.Delete`).

### `PUT /api/v1/library/items`

```json
{"items": [{"type": "movie", "guids": ["plex://movie/5d77…", "tv.plex.agents.custom.x://movie/0b9c…"],
            "rating": 8.7, "audienceRating": 8.3, "refresh": false}]}
```

What Plex holds of an item apart from its files. `rating` and `audienceRating` (points
out of ten; absent leaves the columns, null or 0 is none) are written with
`Projector.ReconcileRatings` under each guid. `refresh: true` says what the provider
answers for the item changed: Plex is asked to refresh it, paced as today
(`Scheduler.EnqueueRefresh`). `type` may also be `season` or `episode`, for a refresh.

After a refresh, which sets an item's ratings to NULL, they are **filled from the rating
badges Plex itself stored at that refresh** (`Rating` taggings, tag_type 316: the first
critic's and the first audience's, in the provider's order) wherever both columns are
empty. On talos (2026-12-02) that rule equalled the columns on 1,280 of 1,284 movies and
553 of 556 shows. So a refresh needs neither the pusher nor a cache, and a rating posted
between refreshes is never overwritten by an older badge.

### `POST /api/v1/library/sync`

```json
{"files": [{"id": "9d1e…", "version": "9f2c…", "keys": ["s01e02"]}]}
```

The pusher's whole library, without the documents. cluster-plex compares it with the
stamps on the live rows of every provisioned section, removes the rows of files it does
not name, and answers the ids it needs posted: those with no row, a missing covered row,
or another version.

```json
{"needed": ["9d1e…"], "deleted": 3, "current": 18997}
```

A file whose `version` is `""` is one the pusher cannot describe yet (its item is not
identified): its rows are kept and it is never needed. An empty list is refused while
stamped rows exist, and so is one that would remove more than half of them, unless
`force=true`: either is what a pusher that has not read its library looks like.

## What stays in cluster-plex

Path mapping and section lookup; the per-section lock; the pacing of refreshes; the sweep
of files gone from disk and the poster repair, which read only the disk and Plex's rows.
Plex's "Scan library" for a provisioned section runs the sweep and marks a sync as wanted;
every answer to the pusher carries `"syncWanted": true` until a sync arrives.

## What leaves cluster-plex (at the cutover's cleanup)

The four informers and their caches (about 130 MiB of the manager's live heap on talos),
`clustarrobj`, `clustarrlib`, `CLUSTARR_LIBRARY_DSN`, the RBAC for
`catalog.clustarr.io` movies, series and their library kinds, the chain resolution and the
shared-Plex-id rule.

## The cutover

`plex.clustarr.source`: `watch` (the default, today's behaviour, the routes answer 409) or
`push` (no informer is started, the routes are the only source). One release sets `push`
and turns the pusher on. Rows keep their `cp:mediaFile` stamps. Every row's `cp:seedKey`
is cluster-plex's own hash today, so the first sync answers every file as needed and each
is posted once; `Apply` then finds the same probe hash, keeps the streams it has (it
replaces them only for a new probe hash), asks for no refresh (the file did not change)
and re-stamps. `watch` and the code behind it are deleted once `push` has run on talos.

## The pusher (clustarr)

In the manager, leader-only (clustarr's ADR for it is its half of this design): a file is
posted when its document's digest moves, deleted when the MediaFile goes, items when their
ratings or what the provider answers move; a sync at a start, and whenever an answer
carries `syncWanted`. It holds no durable state: the versions stamped on Plex's rows are
the record of what was posted.

## As built

- 2026-12-02, cluster-plex: the document and its conversion (`pkg/plexpush`), the four
  routes (`cmd/manager/library.go`), `source: push` in the watcher
  (`clustarrwatch/push.go`), `Projector.DeleteFile`, `Stamps` and `FillRatingsFromBadges`.
  Not deployed; talos stays on `watch`.
- 2026-12-02, clustarr: the client, the documents and the poster that hangs off its
  loop's passes (its ADR-0027; f61ecffa, 664e0656).
- **Run together on kind, 2026-12-02** (a throwaway cluster of its own:
  `k8s/overlays/kind-clustarr` at aea2aa6, one pod, an identifier of its own, unclaimed,
  `source: push`; stock PMS 1.43.5.11079 and its Postgres), driven by clustarr's own
  client and document builder (`TestALivePlexTakesTheLibrary`, with the pod's local admin
  token):
  - a posted file: one movie row under the posted guid, one media row stamped with the
    file's id and the document's version, the part at the mapped path, an H.264 video, two
    audio and one subtitle stream; PMS's `/library/sections/1/all` listed it;
  - the same file after a transcode: the same media row, HEVC and one E-AC-3 stream, the
    other audio track and the subtitle gone, still one item, and PMS listed the new codecs;
  - a sync: current at the posted version, needed at any other; an empty one refused (409);
  - ratings posted and a refresh asked: both columns written, the refresh sent to PMS a
    minute on (the scheduler's quiet time) and `refreshed_at` set; PMS's analysis of the
    projected item skipped as before;
  - "Scan library" (`/api/v1/scan`): 200, and `syncWanted` true in the next answer until a
    sync; a path no library covers: 422;
  - a delete: no live media row, the item trashed, as the projection leaves one.

  Three pods started together answered provisioning 401 until one was left and restarted:
  the unclaimed server's shared `.LocalAdminToken` (CLAUDE.md), nothing of this change.
  Not shown by the rig: a refresh erasing the ratings and the badges putting them back,
  since its stand-in provider answers no item (that rule is held against Plex's schema by
  `TestErasedRatingsAreFilledFromTheBadgesPlexKeeps`); a request forwarded between pods;
  clustarr's poster inside a running manager.
- 2026-12-07, cluster-plex: **dry runs** (`?dryRun=true` on `PUT /files/{id}`, `PUT /items`
  and `POST /sync`), answered under `watch` as under `push` so the cutover can be previewed
  against talos's own database; without it the routes stay 409 under watch. The answers carry
  `"dryRun": true`. A file's is `plan` (`plexproject.Projector.Plan`: item matched/new/moved,
  media same/new/adopted, streams kept/replaced and why, refresh, stamp from/to, what would be
  retired, trashed or removed, and `wouldRemove` rows of the file); items' are the rows whose
  ratings would change and the refreshes that would be asked; a sync's is its answer with
  `deleted` the count that would go and `wouldDelete` up to 50 stamps. A plan is not Apply
  rolled back: it runs in a transaction the database holds read-only (`SET TRANSACTION READ
  ONLY`), so it takes no write lock, burns no sequence id and reads no file. Not planned: the
  folder rows, labels, sidecar streams, markers and the languages the seeder fixes on kept
  streams.
- Not yet: the cutover on talos; the deletion of `watch`.
