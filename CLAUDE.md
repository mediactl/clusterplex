# Cluster Plex

Plex Media Server on Kubernetes, scaled horizontally. The library lives in a
shared PostgreSQL database that every pod reads and writes, every pod runs
Plex and serves the clients one LoadBalancer Service pins to it, and a shim
replaces Plex's helper binaries so transcodes run on other pods. An opt-in
media proxy tier can serve the media bytes itself.

Go module `github.com/mediactl/clusterplex`. One image, four binaries.

## Read before designing anything

- `docs/media-proxy-pattern.md` — the opt-in media proxy tier (not in
  `k8s/base`; chart `proxy.enabled`, off): why it serves bytes itself,
  and how sessions are pinned to pods.
- `docs/configuration.md` — the config system, the Plex preferences an operator
  may set, and the ones this architecture fixes.
- `docs/adr/0003-isolate-plex-in-a-network-namespace.md` — why Plex runs in its
  own network namespace, and why the proxy can therefore hold 32400 itself.
  Supersedes `0002`, which is kept for why the proxy is L4 and for the 32401
  discovery.
- `docs/adr/0005-retire-the-media-proxy-for-gateway-api.md` — **rejected**.
  Sessions are pinned by the Service, not by a Gateway `HTTPRoute`. Read it for
  why `sessionPersistence` is the wrong mechanism, why the Gateway cannot hold
  the address Plex advertises, and why retiring the byte offload is still an
  open question that now needs an ADR of its own.
- `docs/adr/0004-run-plex-on-every-pod.md` — why the lease elects the plex.tv
  owner rather than the pod that runs Plex, and which parts of Plex's state
  stop being shared so every pod can run one. Read it before touching the
  volumes or the election.
- `docs/adr/0001-litefs-over-mvsqlite.md` — **historical**. It is why LiteFS was
  chosen over mvsqlite, and why Plex cannot run as several coordinated instances
  on replicated SQLite. The library has since moved to PostgreSQL, which is what
  made active mode possible; read it for the reasoning, not the current design.

## Layout

| Path | Owns |
| --- | --- |
| `cmd/manager/` | Runs in every pod: leader election, the Plex supervisor, the maintenance fan-out, the job listeners |
| `cmd/proxy/` | The opt-in media proxy tier (chart `proxy.enabled`, off by default; `k8s/base` does not run it) |
| `cmd/shim/` | Stands in for Plex's helper binaries and forwards each invocation to the manager |
| `cmd/maintenance/` | What a CronJob runs to ask the manager to distribute one task |
| `pkg/plex/db/` | The shared PostgreSQL library database |
| `pkg/plex/bootstrap/` | Preparing the PostgreSQL schema, the SQLite shadows and Plex's state directory before Plex starts (upstream's init script, in Go) |
| `pkg/plex/net/` | Plex's network namespace and the plex.tv egress filter |
| `pkg/plex/prefs/` | Merging settings into Plex's `Preferences.xml` |
| `pkg/plex/claim/` | Exchanging a plex.tv claim code for the server's token |
| `pkg/plex/servertoken/` | Claiming before Plex starts, and holding every replica to the plex.tv account in clustarr's Secret (the master copy once it holds a token) |
| `pkg/plex/route/` | Finding the pods to send traffic to |
| `pkg/lease/` | Leader election on a Kubernetes Lease |
| `pkg/maintenance/` | The task catalogue and the fan-out across pods |
| `pkg/hashring/` | Consistent hashing, for both the fan-out and session pinning |
| `pkg/mediaproxy/`, `pkg/proxy/` | Serving media, and the L4 proxy |
| `pkg/remoteexec/` | Running helper binaries locally or on a worker pod |
| `pkg/plex/api/` | A client for Plex's admin API: providers, agents, libraries, refreshes |
| `pkg/plex/codecs/` | Having Plex download the audio decoders a Live TV tune needs, through a short audio-only transcode of a library item, on the lease holder |
| `pkg/plex/activity/` | What Tautulli reads from Plex, read by the manager: streams, plays, watch time, library counts, as Prometheus series and a span per finished play |
| `pkg/plex/provision/` | Reconciling configured providers, agents and libraries into Plex |
| `pkg/plex/declared/` | The declaration clustarr puts to `/api/v1/config` (its ADR-0032): server preferences, providers and libraries in clustarr's paths, its checks, its conversion into the provisioner's config, and its crash-safe copy on the config volume. A stored declaration replaces the values' `preferences`, `metadataProviders` and `libraries` wholesale |
| `pkg/clustarrwatch/` | Following clustarr's catalog: folder rescans and item refreshes |
| `pkg/plexpush/` | The documents a library's owner posts to `/api/v1/library` (a file with its tracks and item chains, items' ratings and refreshes, a sync) and their conversion into `plexproject.Change`. Names no pusher and reads nothing of clustarr's |
| `pkg/plexposters/` | The posters clients ask Plex's photo transcoder for, seen by the proxy (clustarr's compact-posters design, 2026-11-27 §5.4). Built so far: `observe` (`plex.compactPosters.mode`), which claims no request and counts what was asked (`clusterplex_poster_requests_total`), and clustarr's pairing list (`Pairs`). Its `Divert` only parses and queues: it is on every poster request's way to Plex |
| `pkg/plex/search/` | The cloud catalogue in a search of the library (`plex.discoverSearch`, off unless set): Plex gives a managed account of a Plex Home no cloud search, so the proxy adds the titles of `discover.provider.plex.tv` the caller's library lacks to the server's own `/library/search` answer: each as the cloud wrote it for an app that asks for media outside the library (Plex Web, which opens Plex's own page by the row's `source`), and for Plex for iOS, which does not ask and throws its screen away on a `source`, each with no `source`, the page it then asks this server for (`/library/metadata/{24 hex}` and `/children`) answered from the cloud's, where the app's own Watchlist button does the rest (`title.go`; settled on the owner's phone 2026-12-30, "Lock this in"; held by `own_test.go`; an app is added to `asOwnPlatforms` only after a trial, `trial.go`). Who gains them is a rule read at each search (`accounts`; the managed accounts alone unless set, owner 2026-12-30), and it and `mode` follow the config file with no restart. An account is shown what its share lets it be shown of the library: for one whose share names content ratings (a restriction profile is written so) each title's rating is read from the cloud's page of it (given without a token for the better known titles alone) and a title the share does not allow, or whose rating was not given, is not added (owner 2026-12-30). The cloud is asked with no token and no client identifier, so every pod asks it; any doubt leaves Plex's answer as it is. `observe` counts which apps ask which search (`clusterplex_search_requests_total`). `pkg/plex/platform` bounds a client's platform for a metric label |
| `pkg/plex/accounts/` | Whose a token a client sent the server is: plex.tv's list of the tokens with access to the server (`/api/v2/server/access_tokens`: the owner's devices each have one, every other account one made for it and this server) joined to the Home's members (`/api/v2/home/users`: managed, restriction profile), with each share's filters as `Limits` (the ratings allowed or left out, a label needed). Read through the manager's plex.tv relay, so by the lease holder alone; a token is kept as its SHA-256; `Lookup` never waits for plex.tv |
| `pkg/plex/collections/` | Reconciling clustarr's PlexCollections into Plex's collections: the filter compiled as Plex Web encodes it, the members, the presentation, the status and finalizer, on the lease holder; and its PlexHubLayouts into each library's managed hubs (`hubs.go`, `hubs_controller.go`) |
| `pkg/remux/` | Plex Web's DASH streams on the remux pool: classify and parse a shimmed job, the manifest, the fMP4 splitter (`remux`), the cache (`cache`), the ffgo pipeline (`pipeline`), the worker's gRPC server (`worker`), the manager's relay (`relay`) |
| `cmd/remux-worker/` | The remux pool's binary; links ffgo |
| `pkg/video/` | Plex's video conversions on the GPU pool (ADR-0010): parse and classify a shimmed job, Plex's segment cuts and lists (`video`), the Lease that counts them (`lease`), the device measure (`gpu`), the ffgo pipeline muxing in memory (`pipeline`), the worker's gRPC server (`worker`), the manager's relay (`relay`) |
| `cmd/video-worker/` | The GPU pool's binary; links ffgo |

## Invariants

- **The library is PostgreSQL and every pod shares it.** There is no database
  primary to elect and nothing to replicate.
- **One pod talks to plex.tv.** The Lease decides which. Every pod runs under
  one server identity, so several pods publishing at once makes that identity
  appear to move between addresses. Pods that do not hold the Lease have their
  route to plex.tv dropped in nftables.
- **The Lease is the only source of truth for leadership.** Do not reintroduce a
  derived copy such as a pod label; a cache can disagree, and one did.
- **Every pod runs Plex, and the Lease changes nothing about that.** Winning it
  opens a route to plex.tv; losing it closes one. Neither starts or stops Plex.
  There is no `plex-mode`: a pod is serving or it is broken, never up and
  deliberately idle. See ADR-0004.
- **Plex's state is split, and the split is load-bearing.** Shared on the
  ReadWriteMany claim: `Preferences.xml`, `Metadata/`, `Media/`, `Cache/`.
  Per-pod on an `emptyDir`: `Plug-in Support/Databases/` (the shim's shadows,
  rebuilt every start; the Live TV guides' too, each served from a schema
  `epg_<DVR uuid>` of its own), `Logs/`, and the transcode directory. Sharing one of
  the per-pod ones corrupts the library rather than failing loudly.
- **Plex's `Preferences.xml` is merged, never regenerated, and under a lock.**
  It holds the server identity and the plex.tv token, which cannot be
  reconstructed, and every pod merges into the one copy as it starts.
- **Settings the architecture depends on are forced, not defaulted.** The Butler
  schedulers, `PublishServerOnPlexOnlineKey`, `ManualPortMappingMode` and
  `customConnections` are written on every start and *refused* as configuration.
  See `pkg/plex/prefs/required.go` and the table in `docs/configuration.md`.
  Two settings are cluster-plex's *defaults* instead (`prefs.Defaults`, owner
  2026-11-04: `sendCrashReports` off, `DvrIncrementalEpgLoader` on): written
  under the declared preferences on every start, and declarable.
- **Plex's configuration is provisioned through its API, never its
  database.** Providers, agents and libraries are created (never deleted)
  by the Lease holder from `plex.metadataProviders`/`plex.libraries`; a
  library on another agent is only reported unless `switchAgent` is set.
  The clustarr watch reads clustarr as unstructured objects and imports
  none of its code.
- **Live TV is the provisioner's one deletion** (owner, 2026-10-07).
  `pkg/plex/livetv`, behind `plex.liveTV`, adds each of clustarr's
  IPTVProviders to Plex as a DVR: one device registration, the DVR, and the
  full channel map in one PUT (more than the wizard's 480 channels).
  - It deletes only the DVRs and devices of managed HDHomeRun devices: a
    deleted provider's, duplicates, and orphans named by their lineup URL.
  - It never registers a listed device again.
  - Its own informer keeps a missing CRD from stalling the clustarr watch.
  - The PMS calls are in `docs/livetv-pms-calls.md`, recorded against the
    owner's PMS.
- **Plex's collections are clustarr's PlexCollections** (owner,
  2026-11-10; clustarr's `docs/superpowers/specs/2026-11-10-plex-collections-design.md`,
  option A). `pkg/plex/collections`, behind `plex.clustarr.enabled`, runs on
  the lease holder (`collectionsLoop`) and is the one writer of their status
  and finalizer: field manager `cluster-plex`, finalizer
  `clusterplex.io/plex-collection`, both by server-side apply, beside the
  token Secret the only writes cluster-plex makes in clustarr's namespace.
  - It syncs a resource when it is added, when its spec changes or its
    deletion begins, every 10 minutes and after PMS restarts (which also
    drops the cached section Meta, tag lists and GUID indexes). Its own
    status writes wake nothing.
  - **The resource wins; absent keeps Plex's.** Whatever the spec states --
    the filter or members, title, summary, sort title, images, mode, order,
    visibility -- is put back when Plex differs; anything it leaves out is
    never touched, and a smart filter's sort and limit left out are carried
    from Plex's.
  - **A TMDB collection is asked of clustarr's provider** (owner,
    2026-11-17; the design's amendment): `spec.tmdbCollection.id` is a
    normal collection in Plex whose members and unstated title, summary,
    poster and background `ProviderCatalog` reads from the providers
    `plex.metadataProviders` lists (`GET
    {uri}/library/collections/tmdb-collection-<id>` and the children at the
    key it answers; the movies provider answers, the TV one says 404).
    cluster-plex reads no Movie for it. A provider that cannot be asked is
    `CatalogUnavailable` and changes nothing; no movie of the collection
    in clustarr is `Waiting`. The form exists because a smart collection
    never hides its items: Plex flags a hidden row
    (`metadata_items.absolute_index`) from the members it stores
    (`taggings`), and a smart collection stores none.
    `TestLiveATMDBCollectionHidesItsMovies` proves the hiding against a
    real server (`CLUSTERPLEX_TEST_PMS_URL`).
  - **No two resources share a collection.** Each pass maps every recorded
    ratingKey to the oldest resource recording it (`holdsOf`): adoption
    never takes a collection another resource holds (`Conflict`, naming
    the holder), a newer resource recording the same one releases its
    claim, and a deletion spares a collection another resource still
    records. Two resources of one library, title (in any case) and item
    type are a `Conflict` for the newer; two TMDB collections that state no
    title are the same only when they name the same collection.
    The rule is Plex's, not a choice (PMS 1.43.5, 2026-12-30,
    `TestLiveANormalCollectionIsItsTitle`): a normal collection is its
    title, so two made under one title in a library are two rating keys
    over one list of members, and a rename to a title another holds is a
    409. Two smart collections of one title stay apart (each is its
    filter, and a filter may list guids), shown in Plex's sort order.
    So every person's recommended collection cannot be titled alike while
    they are normal collections (owner, 2026-12-30: "Also retitle in
    Plex", "Check Plex first, then build").
  - **A smart collection of members** (owner, 2026-12-30, clustarr's
    `docs/superpowers/specs/2026-12-30-personal-collections-design.md` §4.4):
    `spec.members.smart`, or `spec.recommended.smart` on a recommended
    spec (`Spec.SmartMembers()`; read from either so a spec whose members
    and form are written in two applies is never a normal collection
    between them), keeps the listed members as a smart collection whose
    filter is `type`, the sort, with `smart.unwatched` the library's
    boolean (a movie's `unwatched`, a show's `show.unwatchedLeaves`) and
    `and=1`, then `guid=<g1>,<g2>,...` (`CompileMembers`): the full GUIDs of
    the Plex items the members match, an edition's included. Several of one
    title stand side by side: `firstHolder` calls neither two such specs nor
    a declaration `recommended.everyone` (which is never a collection in
    Plex) a conflict, and `findMembers` tells its own by the recorded
    ratingKey, then (only after that is lost, and only when the spec lists
    labels) by the labels of the unheld smart collections of the title,
    where two are a `Conflict` and none is a new collection; a same-title
    normal, held or agent-made collection is no refusal.
    **A filter of no members is never written**: it would match the whole
    library, so `CompileMembers` refuses no GUIDs and a sync with none
    matched deletes the recorded collection, records no ratingKey and is
    `Waiting` (never `CreateCollection` or `SetCollectionFilter`). A
    recorded collection that is normal is deleted and a smart one made
    (`ActionCreated`, the old key in the message) so a form never lingers
    under a title another holds. The way back (a recorded smart collection
    of members under a spec that is normal members now) deletes the
    resource's own recorded one, and only once every normal rule
    (`firstHolder`, adoption by title, `NotAdoptable`) lets a collection be
    made or adopted in its place; nothing is made under a title another
    normal resource holds (that is `firstHolder`'s Conflict). Every other
    `NotSmart` case stands. A sync that finds no member in Plex is
    `Withdrawn`: the status keeps no ratingKey, content or count. Plex may order the GUIDs as it
    likes: only a different set is drift. `spec.topics` are labels too
    (`TopicLabel`, `Clustarr-topic-<slug>`, clustarr's `topics.Label` byte
    for byte), kept beside `spec.labels` and recorded in `status.labels`.
    `TestLiveSmartCollectionsOfMembersShareATitle` is the proof against a
    real server (`CLUSTERPLEX_TEST_PMS_URL`).
  - It adopts only a person-made collection (`collection://` GUID) of the
    same title (in any case), item type and kind; a metadata agent's is
    `NotAdoptable`.
    Only a 404 for the recorded ratingKey lets it look further, and a
    listing Plex could not answer creates nothing. A normal collection is
    never emptied, and nothing is added or removed when clustarr's items
    cannot be read.
  - A filter is compiled as Plex Web's 4.162.1 encoder writes it
    (`encodeURIComponent` per key and value, `limit` after `sort`, before the
    rules); the design's three references compile byte for byte to the
    filters Plex Web stored on talos.
  - **Images:** a URL is fetched when it changes or a day on, and uploaded
    when Plex's selected image is not the upload of those bytes (Plex names
    an upload `upload://posters/<sha1>`). Only https whose every dialled
    address is public (checked in the dialer), or anything under
    `plex.clustarr.uiURL`'s `/art/`, whose host is allowed `/art/` alone.
  - **Visibility** is the managed hub `custom.collection.<section>.<ratingKey>`,
    which only a claimed server lists (`/hubs/sections/<n>/manage` is 404
    unclaimed).
  - Proven against a stock PMS 1.43.5.11029 (the Syncer end to end,
    2026-11-10): create, drift put back, members added and removed, poster
    once, mode and order, delete. Not yet proven: hub writes on a claimed
    server, and whether a second Plex pod shows a change without a restart.
- **A library's hubs are clustarr's PlexHubLayouts, and a library is
  renamed through `formerNames`** (owner, 2026-11-16;
  `docs/superpowers/specs/2026-11-16-plex-hub-layout-design.md`, the
  contract with clustarr's half). `HubController` (same package, subsystem
  `collections.hubs`, started by `collectionsLoop`) writes a layout's
  status alone under `cluster-plex`, no finalizer.
  - Listed hubs go first in spec order with their three flags; unlisted
    ones keep Plex's order and visibility; a removed entry and a deleted
    layout change nothing in Plex. Moves are the fewest (`PlanMoves`), an
    idle pass is one `GET .../manage` and no status write, and an entry
    that cannot be resolved is skipped while the rest apply.
  - A collection a layout lists takes its hub's visibility from the layout
    (`HubController.Lists` -> `Previous.HubLayout`); `Lists` waits for the
    controller's first look at the CRD so the two never write one hub
    against each other.
  - The entry `recommended: true` stands for every recommender collection
    of the library (owner, 2026-12-29: "manage the position on home for
    *all* recommended", then "a combined \"Hub\" for each library"; the
    design's §8). `HeldCollectionOf` reads which those are (a
    `spec.recommended`, or the label `clustarr.io/recommend-family` and its
    controller owner), `HubSyncer.recommended` orders them (each person's
    own, oldest first, then its rows as `status.recommended.rows` has
    them), and each is placed there as Plex has it: a place only, never a
    visibility write, so `Lists` does not name them and the collection
    sync keeps applying `spec.visibility`. One with an entry of its own is
    that entry's; one with no hub yet is skipped until it has one; a second
    such entry is `InvalidEntry`. `status.hubs[].recommended` marks every
    recommender's hub, listed or not: the ui shows them as one row.
  - `plex.libraries[].formerNames` renames a section in place
    (`RenameSection`) and never creates beside it; two candidates are a
    conflict that changes nothing. Whatever finds a library by title goes
    through `provision.Config.SectionsTitled`, so a PlexCollection's
    immutable `spec.library` keeps working after a rename.
  - Not proven against a server: the rename, the move, the reset and a hub
    made promoted nowhere (the design's §7 lists the requests).
- **Live TV holds the deployment to one Plex pod** (2026-11-09). Every PMS
  refreshes the DVR guides (at its start, and on its own 24-hour timer,
  which the butler setting does not govern) and records the recording rules
  on its own, against the one guide and the one set of rules the pods share,
  and PMS has no setting to turn either off. On the kind rig a second pod's
  PMS refreshed the shared cloud guide at its boot and started a recording
  scheduler of its own. The chart refuses `plex.replicas` above 1 with
  `plex.liveTV.enabled`, and `liveTVNeedsOnePod` (`cmd/manager`) refuses
  to start a pod past the StatefulSet's first, before its PMS starts. The
  converger reads only its own PMS's `/activities` for that reason. A pod
  without the plex.tv Lease still signs clients in: PMS checks an unseen
  token at `servers.plex.tv`, which the egress filter leaves open
  (`plexnet.DefaultBlockedHosts`). `plex.liveTV.severalPods` lifts both
  refusals for a deployment that records nothing: recordings still have no
  owner.
- **One PMS writes the guides, and the managers can build a cloud guide
  themselves** (2026-11-10,
  `docs/superpowers/specs/2026-11-10-guide-writer-and-built-cloud-guide-design.md`).
  With `severalPods` or `plex.liveTV.cloudGuide: manager` the shim
  (plex-postgresql .55, `PLEX_PG_GUIDE_WRITER_FILE`) holds every write on a
  guide's connection that `<Databases>/.clusterplex-guide-writer` does not
  allow: it is not sent, and PMS is told it ran, with the change count its
  text implies and a row id under 2^31 for an insert (refusing would kill
  PMS's loader; `.54`'s ids from 2^62 read as 0 in PMS and killed it too). The plex.tv Lease holder's file reads
  `*` plus `-epg_<uuid>` for each guide the managers build; every other
  pod's is empty (`cmd/manager/guidewriter.go`). The election's first try
  runs before PMS starts, PMS's start waits for it, and a new holder waits
  for its own PMS's guide work to end before it writes `*`. Only the holder
  stages, swaps or copies a load (`loadsNotOurs`). Under `cloudGuide:
  manager` the managers build each cloud guide from `epg.provider.plex.tv`
  (`pkg/plex/epgcloud`, `pkg/plex/guidebuild`,
  `plexbootstrap.InstallBuilt`, `cmd/manager/cloudguide.go`): every pod
  fetches its share into `clusterplex.epg_cache`, a build Job the holder
  starts per plan stages the guide (`cmd/manager/cloudguidejob.go`,
  `plexbootstrap.StageBuilt`, recorded in `clusterplex.guide_builds`; owner,
  2026-11-10: off the Plex pod) and the holder swaps it
  (`plexbootstrap.SwapStaged`, carrying playlists and viewing rows at the
  swap) and writes the DVR's provider row fresh; `cloudGuideBuild:
  inProcess` builds in the holder instead. The converger cancels the
  load PMS starts at a map save and asks for a build instead of a reload.
  The service limits each token and every pod sends the same one, so the
  pods claim slots from one budget row (`epgcloud.Budget`,
  `clusterplex.epg_budget`, `cloudGuideRate` 3 a second), and a 429 holds
  them all. `hack/guidebuild`
  is the oracle against a load PMS made; the rules it settled are in the
  design's "What PMS writes".
- **Media analysis and skip markers are seeded into Plex's database**
  (ADR 0006), the one exception to API-only: Plex's API can write neither.
  `pkg/plexseed` writes clustarr's probe into an unanalysed media item and
  reconciles TheIntroDB's markers, only in the provisioned libraries, never
  over Plex's own analysis, with every row marked (`cp:source`,
  `pv:source=theintrodb`). Since 2026-10-27 it also writes a movie's and a
  show's **Labels** from clustarr's `status.metadata.keywords` (TMDB's)
  through `plexseed.ReconcileLabelsTx` on the chain's first row at every
  apply: PMS keeps no Label from a metadata provider (clustarr's spike,
  2026-10-08), and a Plex refresh rewrites only what the provider answers,
  so labels written here stay. A Label is tag_type 11
  (`plexseed.LabelTagType`, verified on the owner's server with one probe
  label through the API), one `tags` row per name shared by every item,
  each of our taggings marked `cp:source`; a label the owner set in Plex is
  never touched, the same name included. The keywords are part of the
  item's chain key (`Node.Labels`, `clustarrwatch.chainKey`), so a change
  re-applies the item's files. Since 2026-11-17 the item's `spec.tags` are
  labels too, after its keywords (`plexproject.labelsOf`, owner: "import
  lists should be able to add additional tags and metadata to each item.
  This way it's easy to bundle them back into a collection"): clustarr's
  ImportList `spec.listed.tags` puts a tag on every Movie and Series the
  list names, so a smart PlexCollection filtering `label is <tag>` gathers
  the list and follows it. Tags join the chain key only when there are any.
  Since 2026-11-27 it writes a movie's and a show's two **ratings** too
  (owner, of the route for "Top Rated" collection rows: "cluster-plex
  writes them"): `metadata_items.rating` and `audience_rating`, the only
  ratings Plex sorts a library, a smart collection or its own Top Rated hub
  by. PMS fills neither from a custom provider -- it keeps the provider's
  `Rating` list as the item's badges (taggings of tag_type 316) and leaves
  both columns NULL even when the provider also answers `rating` and
  `audienceRating`, and a library on a custom agent has no ratings-source
  preference (a stock PMS 1.43.5.11079 fed clustarr's own answers,
  2026-11-27; talos that day: 1,279 movies and 544 shows, none with
  either) -- and **every metadata refresh of an item sets the two back to
  NULL**, so unlike a label they do not stay. They are therefore not
  written at an apply (which itself asks for the refresh that would erase
  them) but by a pass of their own, `Watcher.resyncRatings` every
  `RatingsResync` (10 minutes): `plexproject.ReconcileRatings`, one
  `UPDATE` a section over the cached Movies and Series, by the guid each
  row carries (`AddRatings`: the keyed form and the prior one; an
  edition's row under the movie's guid), writing only rows that differ.
  Since 2026-12-02 the same statement also runs for a section **as soon as
  Plex reports an item in it finished refreshing** (owner: "push non
  metadata agent data to our Plex items on refresh"): the notification
  follower's sweep ends in `Watcher.putBackAfterRefresh`, so a refreshed
  item's ratings are back about `SweepDelay` (10 s) after the refresh
  instead of up to 10 minutes, once for a burst; the pass stays as the
  backstop. A store of pushed extras (`clusterplex.item_extras`, a
  `PUT /api/v1/items` route and a pusher in clustarr's manager) was built
  and removed the same day (owner: "We shouldn't need a new schema - all of
  the fields are available in the plex db + metadata"; "The previous
  ratings you removed was the correct method"): do not add a schema of
  cluster-plex's own for item data. Plex's own rows already hold every
  rating the provider answered, as the item's `Rating` taggings (tag_type
  316, in the provider's order, `tags.extra_data` `at:type` critic or
  audience, the value in `taggings.text`); on talos that day the first
  critic and first audience tagging equalled the two columns on 1,280 of
  1,284 movies and 553 of 556 shows, so the columns can be derived from
  Plex's database alone when the Movie and Series read goes.
  The critic rating is Rotten Tomatoes' Tomatometer; the audience rating
  IMDb's, else TMDB's, else Rotten Tomatoes' audience score
  (`clustarrobj.ratingsOf`), one source wherever it exists so a sort
  compares like with like; none is NULL, never zero. Ratings stay out of
  `MetadataHash` and the chain key: they drift daily. Not written: the
  two rating images (`at:ratingImage` in `extra_data`); the badges come
  from the tags as before.
  The same pass, and the sweep after a refresh, free a row **stuck on its match result's thumb**
  (owner, 2026-11-28: "Yes, fix the 70 posters stuck on the cloud
  thumbnail"): PMS keeps a match's thumb as the item's and a refresh's
  download replaces it only when that is a new file, so such a row shows
  the provider's source poster through `images.plex.tv` (225 x 336, no
  badge, fetched from Plex's cloud by every client) while holding the
  poster it downloaded, unselected, as its one tagging of tag_type 312.
  `plexproject.ReconcilePosters` writes that tagging's `thumb_url` into
  `user_thumb_url` and stamps `updated_at`: exactly what selecting the
  poster through PMS's API (`PUT /library/metadata/<id>/poster?url=`)
  left once the lock it sets on the thumb field was taken off again
  (`thumb.locked=0`), which is how talos's 70 were repaired by hand that
  day. A row whose thumb the user locked, or with no or several downloaded
  posters, is left alone.
  Configuration stays API-only.
- **The library can be posted instead of read** (owner, 2026-12-02:
  "clustarr posts to cluster-plex *instead* of cluster-plex pulling clustarr
  CRDs"; `docs/superpowers/specs/2026-12-02-pushed-library-design.md`).
  `plex.clustarr.source: push` starts no informer and opens no library
  store: `Watcher.runPushed` keeps only the sections, their locks, the pace
  of refreshes, the sweeps and the poster repair, and the manager's four
  routes (`cmd/manager/library.go`, lease holder, forwarded from any other
  pod) call `ApplyPushed`, `RemovePushed`, `TellItems` and `SyncPushed`
  (`clustarrwatch/push.go`), which call the projector as the watch does.
  - A file's document (`pkg/plexpush`) is `plexproject.Change` as JSON with
    its chain already resolved by the pusher: the guid rules are the
    pusher's, which is also the provider that answers them to Plex.
  - **Nothing is stored but Plex's rows.** `cp:mediaFile` is the file's id
    and `cp:seedKey` the pusher's `version` of its document; a sync compares
    those stamps with the pusher's list, removes rows no file names
    (refused when that is every row or more than half, without `force`) and
    answers the ids to post. Do not add a table for it.
  - After a refresh, a pushed library's erased ratings come back from the
    `Rating` taggings Plex stored at that refresh
    (`plexproject.FillRatingsFromBadges`, only where both columns are
    empty); ratings posted between refreshes go through `ReconcileRatings`.
  - Plex's "Scan library" sweeps the files gone from disk and sets
    `syncWanted`, which every answer to the pusher carries until it syncs.
  - `watch` stays the default and the two never run together: the routes
    answer 409 under `watch`. `TestADocumentConvertsToTheChainTheWatcherResolves`
    holds a posted document to the chain `ResolveCovered` builds, so the
    cutover re-stamps rows without replacing a stream (`Apply` replaces
    streams only for a new probe hash) or asking for a refresh. Collections
    still read Movies and Series, and `PlexIDShared` answers false under
    `push`. Run together with clustarr's client and documents on a kind rig
    (2026-12-02, the design's "As built": a post, a transcode's new
    streams on the same row, a sync, ratings and a refresh, a scan, a
    delete, against a stock PMS). Delete `watch`, `clustarrobj` and
    `clustarrlib` once `push` has run on talos.
- **cluster-plex manages no clustarr resource but the two legacy ones; it
  relays plex.tv's sharing API instead** (owner, 2026-12-03: "Only clustarr
  should manage CRDs. Cluster Plex should attempt to look/appear faithful to
  a plex server, but enhances all of Plex's API endpoints"). No reconciler,
  informer, finalizer or status write joins PlexCollection's and
  PlexHubLayout's. clustarr's manager owns its PlexUsers and PlexSharings end
  to end and shares the server through `/api/v1/plextv`
  (`cmd/manager/plextv.go`): ten of plex.tv's own paths (the friends, the
  invites, a share's sections and settings, the owner's account), each
  answered as plex.tv answers it.
  - The caller's `X-Plex-Token` must be the server's `PlexOnlineToken`,
    checked on every hop -- a forwarded request too, so the forwarding header
    grants nothing -- and `{machine}` must be the server's id,
    `ProcessedMachineIdentifier` (what `GET /` and plex.tv name it; the
    `MachineIdentifier` preference is a UUID that is not).
  - The lease holder asks plex.tv with that token, `ProcessedMachineIdentifier`
    as the client; any other pod forwards to it; `block-plex-tv` refuses all
    of it.
  - clustarr's half: `app/catalog/controller/plex/users` and
    `pkg/plex/sharing` (its plex users design, amended 2026-12-03). Proven
    against a fake plex.tv only; the first call to the real one is unseen.
- **Only `cmd/remux-worker` and `cmd/video-worker` link ffgo.** The
  manager, shim, proxy and maintenance binaries are static and run from a
  scratch image; ffgo (purego) would make them dynamic.
  `TestNoStaticBinaryLinksFFgo` holds it. Browser streams reach the remux
  pool through `pkg/remux/relay` (ADR-0007).
- **A video conversion never runs on Plex's node** (owner, 2026-10-26,
  ADR-0010). Every job that converts video goes to the GPU pool through
  `pkg/video/relay`. When the pool cannot take it, it is refused: there is
  no fallback to Plex's transcoder. The pool writes nothing to disk; it
  muxes in memory and streams back to the relay.
- **The cutter drops a packet whose decode time is not past its stream's
  last, instead of failing the job** (`pkg/video/pipeline/cut.go` `write`,
  2026-11-05; counted and told to `Options.Skipped`). The TS muxer refuses
  such a packet ("non monotonically increasing dts to muxer in stream 1",
  `av_interleaved_write_frame: Invalid argument`), and on talos at 05:00Z
  that refusal ended a Live TV session an hour in: clustarr's relay had
  reopened the provider's connection and spliced the new one in as it
  came, and the copied audio stepped back 47 ms at the splice, under the
  timeline's `stepsBack` (100 ms), which re-anchors only a larger jump.
  The relay now splices forward (clustarr `relay.catchUp`); this is the
  belt under it. `TestASmallStepBackAtASpliceIsDroppedNotFatal` reproduces
  the refusal with the guard bypassed. A copied subtitle (Live TV's DVB) is
  the exception: its packet is moved to just past the last, not dropped,
  since a dropped one is a lost display (`pipeline/subtitle.go`, 2026-12-08).
- **Only the job's video and audio re-anchor the timeline**
  (`pkg/video/pipeline/timeline.go`, 2026-12-08), as in ffmpeg(1): every
  stream's packets take its offset, but a subtitle's step back is the
  cutter's to place. Hallmark Channel's DVB subtitle steps back about 0.6 s
  every 5 to 10 s; re-anchoring on it left a hole in the copied audio at
  each step, 2.3 s of them in 48 s, and the sound ran ahead of the picture.
  `TestASubtitleSteppingBackLeavesTheSoundWithThePicture` holds it.
- **Scheduling lives in Kubernetes, not in the manager.** Maintenance is
  CronJobs calling `/api/v1/maintenance/{task}`, so a call that fails during a
  failover is a failed Job that retries and shows up in `kubectl`.

## Commands

```bash
make build         # manager, shim, proxy and maintenance into bin/
make test          # unit tests
make test-netns    # pkg/plex/net against real network namespaces (needs unshare)
make lint          # golangci-lint v2
make docker-build  # the image (FROM scratch); DOCKER_TARGET=debug adds busybox
make docker-buildx IMG=ghcr.io/mediactl/cluster-plex:<tag>  # publish for linux/amd64 and linux/arm64 (PLATFORMS); needs a builder that runs arm64
# CI publishes both images on every push to main (tags: the 7-char sha, `main`, `latest`; `v*` tags their semver):
# .github/workflows/images.yml builds each platform natively on its own runner and merges the digests, so
# `make docker-buildx` is for an image CI has not built (a branch, a shim ref: `gh workflow run images.yml -f plex_pg_ref=...`).
make helm-lint     # lint and render the chart
make docker-build DOCKER_TARGET=debug  # the e2e suite execs sh, cat and find in the pod
make kind-up kind-load deploy-kind
make e2e           # deploys the kind overlay and runs the end-to-end test
make deploy-kind-clustarr  # the kind overlay plus clustarr stand-ins; refuses a cluster running a real clustarr
```

The end-to-end test is behind the `e2e` build tag so `go test ./...` stays
hermetic. The nftables blocklist is only covered by `make test-netns`.

## Gotchas found the hard way

- **Plex binds 32400 *and* 32401.** It exits with "Error binding acceptor:
  Address in use" if either is taken, within a tenth of a second and with the
  reason only in its own log. This no longer collides with the proxy, because
  Plex binds them inside its own namespace — but it is exactly why provisioning
  that namespace is fatal on failure rather than best effort. Plex started in
  the pod namespace lands on the proxy's port and dies this way.
- **Plex has no setting for its listen address or port.** It is confined with a
  network namespace rather than steered with a rule; see `pkg/plex/net` and ADR
  0003. Nothing shells out for it and the image carries no `iptables`.
- **Never set `Pdeathsig` on a process started in the namespace.** It fires when
  the *forking thread* exits, and that thread is a temporary one the Go runtime
  retires whenever it likes — so Plex would be killed at random. `pkg/plex/net`
  rejects it rather than letting it be set.
- **Plex advertises `169.254.1.2` to plex.tv,** because that is the only address
  it can see. Set `plex-external-url` (chart: `plex.externalURL`) to the
  address clients can reach, or several comma-separated in the order to try
  (a LAN name and an internet name); see `docs/configuration.md`.
- **`ProcessedMachineIdentifier` is what clients see as the server ID.** Plex
  derives it from `MachineIdentifier` with a salt you cannot reproduce, and
  **never recomputes it**. Change the UUID without deleting the derived value
  and clients keep seeing the old server forever.
- **A helper binary only reaches the library if the manager gives it
  `LD_PRELOAD`.** The shim removes it from Plex's environment once it has
  loaded, so that Plex's ordinary children do not inherit a musl-linked
  library, and re-injects it only when it sees Plex exec a scanner itself. It
  never sees ours: Plex execs `cmd/shim`, which forwards the call to the
  manager, and the manager starts the real binary. Without the preload the
  helper opens the per-pod SQLite shadow instead of PostgreSQL, finds nothing
  in it, and **exits 0 having done nothing** — so `Plex Media Scanner
  --analyze` leaves `media_streams` empty and playback fails with
  `s1001 (Network)`, the server having logged "video has neither a video
  stream nor an audio stream". `execServices` sets `Executor.Env` for this
  reason. The scanner's own log is the tell: with the preload it reaches
  "Analyzing media parts", without it stops at "Opening 20 database sessions".
- **A provisioned section's rows are a projection of clustarr's MediaFiles,
  and Plex's scanner never runs for it (ADR-0008, 2026-10-15).**
  `pkg/plexproject` writes `metadata_items` (keyed by guid under one rule,
  `plexproject.GUID`, with no `hash` so Plex fills the rest on refresh; a
  whole-section reconcile asks again for every row whose `refreshed_at` is
  still NULL, since the first ask is held in memory and a row Plex never
  refreshed has no extras -- `Projector.refreshNeverRefreshed`, 2026-11-17),
  `directories`, `media_parts`, `media_items` (stamped `cp:mediaFile=<uid>`,
  `media_analysis_version` 8) and, through `pkg/plexseed.SeedTx`, the
  streams and markers, from the MediaFile the watcher hands it; a path or
  probe change updates the same row; a deleted file trashes its rows and
  the items left empty, and an item keeping another version keeps no
  deleted one beside it (`plexproject.clearSuperseded`, after every delete,
  move and apply; a `cp:missing` row stays for the sweep to put back), since
  Plex showed such a row as the item's missing file until the empty-trash
  job ran (every upgraded episode, talos 2026-10-27). A node's row is found by every key it may carry
  (`plexproject.locate`): its guid or prior custom form, a movie's with any
  `/edition/<title>`, a season's or an episode's place under its parent,
  and the row the file's media hangs off while stamped for the same item
  (`cp:itemUID`). Never look one up by a single exact guid: Plex's refresh
  rewrites a row's guid to whatever the provider answers, and the exact
  lookup left 73 bogus movie editions and 454 episode twins in Plex's trash
  on talos (2026-10-16 to 27). A file that moves to another item
  soft-deletes its row there instead of carrying it along, since PMS's Empty
  Trash removes a trashed item only through its deleted media rows
  (captured on stock PMS 1.43.5). An episode is keyed by its Plex id only
  inside a season Plex knows (`plexproject.EpisodePlexID`, the provider's
  own rule). A movie file's `spec.edition` is Plex's edition: `edition_title`
  and the guid `<guid>/edition/<path-escaped title>`, under which Plex keys
  the edition's watched state, so a re-key moves it.
  Plex 1.43 scans a library inside its own process,
  so the shim never sees a scan: the proxy catches the plain-HTTP
  `POST /library/sections/{id}/refresh` and sends it to `--scan-route`
  (the manager's `/api/v1/scan`, 404 for an unprovisioned section so the
  request goes on to Plex, a reconcile on the lease holder, forwarded
  there from any other pod), the 6-hour resync reconciles every section,
  and `Plex Media Scanner --analyze --item N` -- the only thing the binary
  still does -- is answered exit 0 for a projected item. A TLS client's
  scan still reaches Plex until the proxy terminates with Plex's
  `Cache/cert-v2.p12`; that walk changes nothing once the projection is
  current. Debug with `SELECT extra_data FROM plex.media_items WHERE
  extra_data LIKE '%cp:mediaFile%' LIMIT 3` and
  `curl -X POST http://<pod>:8080/api/v1/scan?section=1`. The field paths
  the watcher reads are declared once per kind (`clustarrwatch.FieldPaths`)
  and checked against clustarr's CRDs (`TestEveryFieldPathExistsInClustarrsCRDs`),
  which found the watcher reading a `seriesRef` no MediaFile has.
- **The scanner authenticates with `.LocalAdminToken`, not `X_PLEX_TOKEN`,
  so analysis works only on the pod whose Plex started last.** Plex writes a
  fresh local token to that file on every start (`SafelyWriteFile`: a temp
  file renamed over it, so neither a symlink nor a file mount survives), the
  file is on the shared claim, and `Plex Media Scanner` reads it for the
  `X-Plex-Token` it sends to `127.0.0.1:32400` -- the path is built in the
  binary, and `X_PLEX_TOKEN` in its environment does not change it. The
  other pods' Plex have never seen that token: Plex logs `Refreshing tokens
  inside the token-based authentication filter`, a plex.tv lookup with
  `unknownToken=`, `authenticating user as guest`, `Signed-in Token ()` and
  a 401; the scanner logs `Unable to allocate a changestamp from the
  server` and **exits 0**, so `media_streams` stays empty and playback fails
  with `s1001` exactly as a missing `LD_PRELOAD` does. Proven on
  kind-cluster-plex, 2026-09-30: one `PUT /library/metadata/N/analyze` with
  the owner's token, sent to each pod, analysed on the last-started pod and
  401'd on another, both jobs inside Plex's namespace. Helpers first ran in
  the pod namespace, where Plex logged the call-back as `169.254.1.1
  (Subnet)`, and that was taken for the cause; moving them into Plex's
  namespace (`remoteexec.Executor.Start` is `plexnet.Network.StartProcess`
  for every job) made the log say `Loopback` and changed nothing else. The
  file's token is accepted from the subnet too. Not fixed yet.
- **"The recording conflicts with other recordings" can be a grab nobody
  watches, not a schedule clash.** PMS ends a Live TV grab only when its
  client reports that playback stopped. A client that is killed or goes
  offline mid-play reports nothing, so its grab keeps a tuner until PMS
  restarts. With the account's one connection, that blocked every tune on
  talos for six hours (2026-10-20). The tell is PMS's `Timed out waiting
  for available tuner (waited 300 seconds)` while clustarr's relay reports
  `clustarr_livetv_tuners_in_use 0`.
  - `pkg/plex/livetv.StaleGrabs` cancels a Live TV grab's activity after
    `plex.liveTV.staleGrabAfter` unwatched: `DELETE /activities/<uuid>`,
    the only call that ends a grab.
  - Two calls that don't: `DELETE /livetv/sessions/<id>` is 404, and a
    stopped timeline only counts from the grab's own client.
- **PMS loads a Live TV guide into a file of its own and renames it into
  place.** A guide reload copies Plex's bundled database to
  `<guide>-loading.db`, fills it, and renames it onto the guide's file
  (talos, 2026-10-21: the guide file was born when the load began). The shim
  goes by file name, so a load never reaches the guide's schema on its own.
  The manager copies each load in (`plexbootstrap.ImportGuide`,
  `cmd/manager/guides.go`): a staging schema, swapped in by renaming, so PMS
  never waits on the swap. See "The guide, in PostgreSQL" in
  `docs/configuration.md`. **Since 2026-11-04 the load itself can be
  PostgreSQL's** (`plex.liveTV.guideLoadsInPostgres`, off by default;
  `docs/superpowers/specs/2026-11-04-guide-loads-in-postgresql-design.md`):
  the shim (`PLEX_PG_GUIDE_LOADS`, in plex-postgresql .48, inert; .50 raises a
  table's id sequence after a load's statement that assigns an id, in its own
  savepoint since .53; on talos since rev 221 with the value unset, where the
  start rule ran clean; proven on the kind rig 2026-11-05 for an XMLTV and a
  12-channel DIRECTV cloud load alike, `hack/guidediff` empty for both) asks the manager
  over the guide socket to `stage <load file>` at its open, the manager
  marks the guide's staging schema loading and writes a marked shadow
  (`plexbootstrap.ShadowMark`, SQLite's `application_id`) over PMS's
  template copy, PMS loads into `epg_<uuid>_next` through the shim, and the
  `swap` at PMS's rename renames the schemas (`plexbootstrap.SwapLoaded`)
  instead of copying. The mark is how the swap tells a staged load from a
  SQLite one; every shadow the manager builds carries it, so a test's "load
  PMS made" must clear it (`PRAGMA application_id = 0`). A rename the manager
  never answered is recovered by the poll once the guide file carries the
  load file's inode, which the stage records (`plexbootstrap.RecoverLoads`;
  the DVR's `refreshedAt` is no evidence: a cancelled refresh moves it, a
  failed load does not), and a failed load's staging schema is cloned clean
  again; a start drops every staging schema and load file. `hack/guidediff` diffs two guide schemas table by table,
  the oracle a load made both ways must pass.
- **PMS replaces a Plex block's channel map with its own pairing at the end
  of a load that fails** (2026-11-04: every cloud load failed on the shim's
  FTS block, and NBC landed on CNBC 355). The converger saves a map only when
  the lineup hash moves, so `Converger.restoreMap` reads the device's saved
  map back (`plexapi.Client.Device`) when the DVR's `refreshedAt` moves or
  every 10 min, and saves the tuner's pairing again when it differs, at most
  once an hour per device (`DVRChannelMapRestored`), since every save is a
  whole load.
- **Nothing refreshes a Plex cloud guide but the converger's daily reload
  (2026-11-04).** PMS refreshes guide data through the butler task
  `ButlerTaskRefreshEpgGuides` (about 2 am), and every butler task is off
  (`prefs.DisabledButlerTasks`, each pod running its own scheduler), so an
  IPTVProvider block on one of Plex's own lineups (`spec.plexGuide`, DIRECTV
  Mobile on talos) had its 14-day window move only when its channel map was
  saved: six whole loads that day, none a refresh. Every load is the whole
  guide (PMS 1.43.5: all mapped channels, 14 days in two 7-day steps, about
  30 min for 233 channels; its hidden `DvrIncrementalEpgLoader` pref, off in
  PMS, is on here since 2026-11-04 as a `prefs.Defaults` entry and untested
  until the first load under it), so a map change costs a load whatever its
  size. The lease
  holder now reloads each cloud block's guide once a day
  (`Converger.refreshCloudGuide`: within `plex.liveTV.guideRefreshWindow`,
  UTC hours, default 8-11, when the guide's horizon is under seven days
  away (`GuideHorizon`, the schema's latest airing); never
  during a load, a recording or a Live TV session, `DVRGuideRefreshWaiting`).
  See "The cloud guide's daily reload" in `docs/configuration.md`.
- **PMS's incremental guide refresh streams the whole guide it holds
  through one statement, and the shim's five-minute statement timeout
  killed it (2026-11-04).** The nightly `RefreshEpgGuides` butler task,
  and the refresh PMS starts at boot when the DVR's provider row
  (`media_provider_resources`, `pv:lastChunkEndedAt`,
  `pv:timeOfLastRefresh`) reads stale, begin with one SELECT of every
  item with its airings, parts, settings, parent and grandparent (98,180
  rows for 248 channels, 657 ms on the server) and work each row as it
  streams, past five minutes; PostgreSQL cancelled it, the loader died
  with an uncaught exception, the "Refreshing guide data, Initializing
  0%" activity stayed as a ghost until the next restart (DELETE
  /activities answers 200 and changes nothing), and PMS retried every
  five minutes. plex-postgresql `v1.3.17-clusterplex.46` runs a guide's
  connection with no statement timeout. The butler task itself is off with
  every other (`prefs.DisabledButlerTasks`), so no nightly refresh ever
  ran here; since the same day `prefs.GuideRefresh` keeps that one task on
  with Live TV (the window, `ButlerStartHour`/`EndHour`, is the operator's,
  in the pod's UTC), the refresh is incremental (`DvrIncrementalEpgLoader`,
  a default: two-day chunks, ~10 min for 248 channels, "Step 2/7: skipping
  chunk for incremental loading"), it cannot be run by hand (`POST
  /butler/RefreshEpgGuides` does nothing outside its schedule) and it moves
  the DVR's `refreshedAt` whether it completed or was cancelled, so
  `Converger.refreshCloudGuide` is the
  fallback: a cloud guide whose latest airing ends within seven days
  (`GuideHorizon`, read from its schema) is reloaded whole in the window.
  Shim .47-.49 (Dockerfile `PLEX_PG_REF=v1.3.17-clusterplex.49`) then
  fixed three statements of the refresh's own the translator missed (an
  ICU `COLLATE` after an `IN` list, an escaped `''` in a literal, backticks
  under a collation). **A refresh is not atomic:** PMS empties a two-day
  chunk's window for every channel before it refills it channel by
  channel, so a cancel (the owner's `DELETE /livetv/dvrs/32/reloadGuide`
  from Plex Web, 2026-11-04 19:34Z, 83 of 248 channels in) or a failure
  mid-chunk leaves the unfetched channels with no airings for those two
  days, and PMS writes the provider row as refreshed to the horizon
  anyway, so nothing re-runs it until the next night; the repair is to
  stale the row and restart PMS. That is the case for the manager writing
  the guide itself (`docs/superpowers/specs/2026-11-04-cloud-guide-loader-design.md`,
  parked).
- **Live TV's "Could not tune channel" can be a missing audio decoder,
  not the tuner.** Plex's transcoder ships without AAC, MP2 and MP3
  decoders, among others. PMS downloads each into `Codecs/<transcoder
  build>-<platform>/` on the config volume, but only when it transcodes a
  file it has analysed. A Live TV stream is never analysed, so a tune never
  downloads one.
  - **The tell:** the transcoder logs `[stream_segment,ssegment] sample
    rate not set` and exits 234, then PMS logs `Recorder: Error 16`.
  - **When it happens:** a new config volume, a PMS upgrade into a new
    folder, or a new architecture. talos's arm64 Plex had no AAC decoder
    until 2026-10-20.
  - **The fix:** `pkg/plex/codecs` has the lease holder ask for an HLS
    transcode of a library item that copies the video and converts the
    audio, and fetch its first segment. Fetching is the only proof: the
    variant playlist lists every segment of the file from the start. It asks as "Plex for Android (TV)"
    with HEVC appended, because Plex Web's profile copies only H.264, and a
    decision that converts the video (allowed since 2026-10-26,
    `TranscoderCanOnlyRemuxVideo=0`; until then refused with decision 4010,
    "maximum simultaneous video transcodes") is refused. It records what
    it fetched in `Codecs/.clusterplex-prefetch.json` per platform and PMS
    version.
  - **Pods of another architecture** share the volume but not the
    decoders. They get theirs only while one of them holds the Lease.
- **The PostgreSQL shim is lossy in two known ways.** Library search returns
  nothing, because it translates Plex's full-text `MATCH` into a constant false
  predicate; and title ordering follows PostgreSQL's default collation, because
  Plex's `naturalsort` collation has no equivalent. Both are upstream, in
  `cgnl/plex-postgresql`.
- **The shim must be built against the musl Plex bundles,** which is why its
  Dockerfile stage is pinned to Alpine 3.15 rather than something current.
  Upstream publishes no Linux binaries.
- **Viper lowercases nested map keys.** `FriendlyName` silently becomes
  `friendlyname`, and Plex preference names are case sensitive. Preferences are
  a list of name/value pairs for that reason.
- **Plex can die without the supervisor noticing.** It runs under a subreaper
  that stays alive while any descendant does — that is what stops Plex's
  vfork re-exec looking like an exit — so `cmd.Wait` keeps blocking and
  `OnUnexpectedExit` never fires. The health watch is the only thing that
  finds out, and what it does about it is `Supervisor.Restart`, not exiting.
  The pod is still replaced once Plex has been restarted `plexRestartLimit`
  times inside `plexRestartWindow`. A corollary: `plexHealth.record` fires
  once per *run* of failures, not once ever, or a Plex that never comes back
  would be left alone at 0/1.
- **Plex's crash dumps are deleted on every start,** by the manager's
  bootstrap (`pkg/plex/bootstrap`), to keep CrashUploader from running. A crash
  therefore leaves no dump behind by the time anyone looks at the pod, and
  "no crash report" says nothing about whether Plex crashed. The host's
  kernel log is the record that survives: `dmesg -T | grep segfault` names
  the faulting thread and library.
- **A stale `plexmediaserver.pid` stops Plex starting.** It outlives the
  container on a persistent volume and container PIDs repeat, so the supervisor
  removes it before every start.
- **PMS 1.43.4 answers 404 to `POST /library/sections/all`,** the form its
  own API docs give for creating a library. `plexapi.CreateSection` falls
  back to `POST /library/sections?type=movie&location=…`, which works and
  honours `metadataAgentProviderGroupId`. A clustarr match is stored in
  `metadata_items.guid` as `<provider identifier>://<movie|show|…>/<uid>`,
  exactly `clustarrwatch.Guid`'s form (both seen on kind-cluster-plex,
  2026-09-30).
- **kind-cluster-plex runs Plex from clustarr's Helm chart, not from this
  repo's manifests** (2026-10-08). Its `clustarr` release installs this chart
  as the `cluster-plex` subchart in `clustarr-system`, pinned by version from
  `oci://ghcr.io/mediactl/charts` (`make chart-push`; bump
  `charts/cluster-plex/Chart.yaml` for every chart change). The
  `k8s/overlays/kind-cluster-plex` overlay that ran it in `media` until then
  was deleted: applying it now would start a second Plex with the same
  machine identifier and plex.tv token. Roll a new image there with
  `helm upgrade clustarr` and `cluster-plex.image.tag`.
- **The chart and `k8s/base` are two installs of one design, and they
  drifted.** By chart 0.2.0 the chart's client Service still selected the
  media proxy Deployment, its Plex port was `pms` where the base targets
  `proxy`, and its Role could not delete a Lease. `test/manifests`
  (`parity_test.go`) now holds the chart's Plex pods, client and headless
  Services, PDB and Role to the base: change both, or the test names the
  difference. Its render helpers open every file under `k8s/` and the chart
  (`trackInputs`), because kubectl and helm read them in a subprocess the
  `go test` cache cannot see, and an edited template once passed on a cached
  result.
- **`go test ./...` passing does not mean the cluster works.** Nearly every bug
  in this repo so far was only visible in a real cluster.
- **A changed schema file means `make postgres-init-sql`.** The chart ships
  what the manager's first start loads as CloudNativePG init SQL
  (`postgres.cnpg.enabled`, `charts/cluster-plex/files/postgres-init-sql/`,
  made by `plexbootstrap.InitSQL`; a test in `pkg/plex/bootstrap` and one in
  `test/manifests` fail until it is regenerated). It is the load rewritten
  for a server to run: the operator runs a file as one batch that all
  happens or leaves no database, as the superuser, so every statement is in
  a `DO ... EXCEPTION` (the dump has two that always fail), the dump's
  `COPY FROM stdin` is an `INSERT`, and each file does `SET ROLE` to the
  database's owner and puts the session back. Under the switch the manager
  creates no schema and no extension (the `Database` resource's; it waits
  and names what is missing), and a schema whose comment holds the image's
  revision (`clusterplex/schema-revision=<hash>`, the last file's) is sent
  nothing. cluster-plex still makes and reads no CloudNativePG object:
  clustarr's manager declares them (clustarr's ADR-0033). Init SQL runs
  only when a database is created, so the load in Go stays, and is what an
  existing database and an image newer than its chart both get.
- **The image is `FROM scratch`: no shell, no `cat`, no `curl`.** Plex's
  binaries carry their own musl loader and libraries, ours are static, and
  what used to need bash, psql, sqlite3 and python3 -- upstream's init script
  -- is `pkg/plex/bootstrap`. `kubectl exec` therefore finds nothing to run;
  build with `DOCKER_TARGET=debug` for busybox in `/bin`, or attach one with
  `kubectl debug --target=plex` and read files through `/proc/1/root`. Plex
  does call `/bin/sh` -- its plug-in host's Python, looking for a C compiler
  when `uuid` is imported -- and copes without one: the same plug-ins start,
  with the same warnings (checked 2026-09-30 by booting Plex in both images
  with a logging stub as `/bin/sh`).
- **Plex's bundled ffmpeg is stripped of `lavfi`,**
  so generate test media on the host and copy it in. Plex writes a local admin
  token to `.LocalAdminToken` in its state directory, which is the way to call
  the API on a claimed server.
- **An idle video worker gives FFmpeg's freed memory back itself**
  (2026-11-25). The CPU pool's worker held 1,030 MiB with nothing to convert,
  a day after the last of its 27 conversions: 967 MiB in 22 glibc malloc
  arenas, 23 MiB of Go heap in use. FFmpeg's threads allocate from one arena
  each, and an arena shrinks only from its top, so what a conversion freed
  stays resident under whatever small allocation outlives it. When the last
  running pipeline returns -- an abandoned one included -- the worker calls
  glibc's `malloc_trim` (`worker.Server.Idle`, `pkg/malloctrim`, through
  purego since the binary is built without cgo) and logs what the process
  held before and after. Not measured on a pod yet: the test is the
  mechanism in small (240 MiB freed in one arena stays until the trim). The
  remux worker does not trim. A container's usage beyond its working set is
  page cache of the media it read over NFS, not this.
- **A Plex id two of clustarr's items record keys no row** (2026-11-26).
  clustarr's provider answers an item under `plex://<type>/<id>` only when
  the id names that one item ("an id two items claim names neither",
  `ui/projection`), and PMS reads a row it holds under a `plex://` guid from
  the provider by that id. The projection keyed by the id regardless: a scan
  made a second Series for Panty & Stocking with Garterbelt, both recorded
  the show's, the seasons' and the episodes' Plex ids, the provider answered
  404 for each, and Plex's "Updating Metadata" for both seasons never ended
  (it held every later refresh of the show too; only a Plex restart clears
  it). Now the watcher serves an item with such an id moved off `PlexID`
  (`clustarrobj.Object.WithoutSharedPlexIDs`, `Watcher.PlexIDShared` over an
  index of the item caches), the row is keyed by the provider's own guid and
  still found by the id it was keyed by (`plexproject`'s `keys`), the other
  items recording an id are applied again when one arrives or goes
  (`rekeySharers`), and a collection member is keyed the same way. With it,
  `refreshNeverRefreshed` asks for a row once under the guid it carries and
  again after a day (`Projector.RefreshAgain`), where it asked at every
  whole-section reconcile; what it asked is in memory, so a restart asks
  once more. Not seen on a cluster: the tests are the watcher's, over a fake
  client, and the projector's against PostgreSQL.
- **Where the Plex pod's CPU and memory go, measured on talos 2026-12-02**
  (plex-0 up 4.2 days, 1 pod, ed3f8ca; cgroup `cpu.stat` and `/proc` read
  from the node with `talosctl`, since the pod has no shell). CPU, 93
  millicores on average: PMS 81, the manager 10, the plug-in host and tuner
  under 1. Memory, 665 MB anonymous: the manager 441 (190-210 MiB live
  heap, 130 of it the clustarr caches `source: push` removes), PMS 173
  (musl's allocator in 1,183 small maps; nothing to set), plus about
  400 MB of page cache from transcode segments, which is why
  `memory.events` counts `max` and never `oom`.
  - **84% of PMS's CPU is its own purge of a guide the managers build.**
    Every five minutes after the last one ended, PMS's `EPG[xmltv]: Purging
    N airings which completed in the past` (a debug line) loads and
    "destroys" every airing that ended over three hours ago (N was exactly
    the guide's `media_items` with `ends_at <= now - 3h`), one small query
    at a time, on its generic thread pool: 28 CPU-seconds for 2,530 airings
    on a Pi 5, and about 7 more in PostgreSQL (its primary runs at 170
    millicores through a purge, 15 between). The shim **holds** the
    deletes (the guide's writer is the managers' build), PMS is told they
    ran, so nothing is deleted and the next purge finds the same airings
    and the 500 an hour that ended since: the cost climbs from nothing at a
    build to the next build. **Fixed 2026-12-02** (owner: stop PMS's work on
    the guide data): the guides' writer trims a built guide itself every
    five minutes, fifteen minutes ahead of PMS's three hours
    (`guidebuild.Trim`, `cmd/manager/guidetrim.go`, `plex.liveTV.trimAired`,
    on by default): the airing, its part, an item left with no airing, a
    season with no episode, a show with no season, their taggings and a
    channel's tagging on what no longer airs there, and lowered counts on
    what still airs. A trimmed guide equals, row for row, a build at that
    moment from the same listings (`TestATrimmedGuideIsTheGuideBuiltThen`,
    the builder as oracle). On the kind rig (stock PMS 1.43.5, an XMLTV DVR,
    a build aged nine hours): trim off, PMS purged 20, 24, 24 airings five
    minutes apart and the guide kept all 51; trim on, the first pass took 24
    airings and 56 items, and PMS's next three purges found 0 with the hubs
    still served. Searched both histories for an earlier manager-written
    guide with partial refreshes: none; the built guide (2026-11-10) is the
    path that bypasses PMS's loads, and the hold that made the purge loop
    shipped with it (plex-postgresql .54/.55, 2026-11-09).
    How it was found: no request and no log line at info; `/proc/<pid>/task`
    showed the time on `PMS GTP` threads; `pg_stat_user_tables` deltas
    showed only the `epg_` schema read; `PUT /:/prefs?logDebug=1` for one
    cycle, read from the node at `/proc/<pms pid>/root/.../Logs`, named it.
  - **The log tailer took a 256 KiB buffer for every file followed, every
    second**, read or not: 1.2 MB/s, all of the manager's idle allocation
    and what paced its collector (a cycle every 87 s over a 200 MiB heap).
    A pass now reads a file only when its size moved, through one buffer
    (`TestAPassWithNothingNewTakesNoReadBuffer`).
  - **An uploaded background is `upload://art/<sha1>`**, not
    `upload://arts/`: `Posters` never matched one, so the one collection
    with a background fetched and uploaded it on every ten-minute pass
    (`testdata/arts.json` is PMS's answer; the fake PMS had been written
    from the code).
  - What the manager asks of PMS on a timer is small beside these: the
    health check (three requests every 10 s) and the stale-grab poll (three
    every 30 s) cost PMS 3-6 ms each; the library count (every 5 min) 0.4 s;
    a collections pass (every 10 min, 60 collections, each section listed
    whole) about 3 s. `plex.goGC` and `--pprof` (`plex.pprof`) are there to
    size and measure the manager; nothing had profiled it before.
  - **On talos since 2026-12-03 01:19Z**: adbee9d, the branch
    `deploy/plex-cpu-2026-12-03` (ed3f8ca plus this record's four commits;
    tag `deployed/2026-12-03-adbee9d`), with plex `goMemLimit` 768MiB and
    1536Mi, and the Plex database's `shared_buffers` at 128MB (a CNPG
    rolling restart, about 40 s, Plex serving throughout). Over the first
    15 minutes PMS ran at 12 millicores and the container at 19 (81 and 93
    before), and node 33's five-minute bursts to 1.1-1.6 cores were gone;
    six hours on, PMS 8 and the container 12, plex-0 388 MiB (726 before),
    the database primary 436 MiB and the replicas about 205 (960, 412 and
    348 before). A guide rebuilt more often than every 2¾ hours leaves the
    trim nothing to take, so a trim log quiet for hours is not a stopped
    trim. `plex.goGC` and `postgres.statementCache` are set in talos's
    values but inert: the chart talos carries (0.4.1) has neither.
- **The database password is read where a connection is opened, never
  kept** (2026-12-30; owner: "Do this", of the shim reading the file). The
  Secret's key is mounted beside the variable
  (`/var/run/secrets/clusterplex/postgres/password`,
  `CLUSTERPLEX_POSTGRES_PASSWORD_FILE`), and `db.Config.CurrentPassword`
  reads it each time: the pool through pgx's `BeforeConnect`, every other
  connect through `Config.DSN()`, Plex through the shim
  (`PLEX_PG_PASSWORD_FILE` in `pgEnv`, plex-postgresql .64). So `DSN()` is
  rendered when a connection is to be opened, not once into a field, and a
  new consumer of the password takes the `Config`, not a string. Mount the
  Secret whole, never with `subPath`: the kubelet never rewrites a
  `subPath` file (`test/manifests/postgres_password_test.go`). The server
  takes a new password about 90 s before the file changes (CloudNativePG at
  once, the kubelet at its sync period), and the connections opened in
  that window are refused. Held sessions are untouched and a quiet pod
  notices nothing, but the shim's pool grows on demand, so a pod that has
  to open connections fails requests and misses health checks: past 30 s
  Plex is restarted in place, past 90 s the container (kind, 2026-12-30,
  `docs/configuration.md`, "A rotated password"). A change to the pod's
  annotations makes the kubelet rewrite the file within a second. A
  password goes into
  a connection string quoted (`quoteValue`; the shim's `conninfo_value`):
  bare, a space ends it and a backslash escapes what follows.

## Conventions

- Logging is `slog` through `pkg/logging`, clustarr's contract
  (`docs/superpowers/specs/2026-11-10-structured-logging-design.md`;
  `docs/configuration.md`'s Logging section): one root per process
  (`logging.Root`, service `manager`, `proxy`, `video-worker`, `remux-worker`,
  `maintenance`, `guide-build` under namespace `cluster-plex`), every
  component handed `logging.SubsystemLogger(root, "<name>")` with the name a
  literal in `pkg/logging/subsystems.go`, a type refusing a nil `Logger`
  where its work starts (`errNoLogger`), `err` the one error key, no
  `slog.Default`, no `"component"` attribute, no `log()`/`logger()` helper
  inventing a logger, no print past the logger but `cmd/shim`'s and the
  maintenance Job's usage error (`test/guards`). Levels come from
  `config.yaml`'s `logging:` section, re-read every 10 s, then set flags,
  then `LOG_LEVEL`/`LOG_FORMAT`. Plex's own log files are read into the same
  stream by `pkg/plex/logs` (`pms`, `pms.*`, `shim`) and deleted once read.
- Packages under `pkg/plex/` are named for their directory (`db`, `net`,
  `prefs`, `route`, `bootstrap`) and imported as `plexdb`, `plexnet`,
  `plexprefs`, `plexroute` and `plexbootstrap`: `net` would shadow the
  standard library and `db` the usual variable name. Alias every import the same way, so call sites read alike.
- Formatting rules for every file type are in `.editorconfig`; line endings
  and generated or vendored paths are in `.gitattributes`.
- Tests are table-driven with testify, and name the behaviour rather than the
  function. Anything worth a comment about *why* goes in the test name or a
  comment above it.
- Commit messages are plain imperative sentences, matching this repo's history.

A projected MP4 carries Plex's streaming flag (2026-10-27,
`media_items.optimized_for_streaming`, `SeedVersion` 3): Plex Web
direct-plays a progressive MP4 only when that flag is 1, else it asks PMS
to remux the file into DASH on Plex's own node, and Plex's analysis, which
sets it, never runs on a projected row, so 5,812 seeded MP4s carried none
and every Plex Web play of one was a remux on the Raspberry Pi. The
projection reads the file's leading boxes (`plexseed.FastStart`, through
`Files.FastStart` under the sweep's timeout) at each apply of an ISO base
media file and writes 1 (moov first) or 0 (mdat first); an unread file
keeps the column. Direct streams that remain go to the remux pool
(`remux.enabled`), never Plex's transcoder on the Pi.
