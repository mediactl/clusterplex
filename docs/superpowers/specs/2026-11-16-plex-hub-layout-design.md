# Library renames and PlexHubLayout (cluster-plex half)

Status: built 2026-11-16, not deployed. Proven against the fake PMS only
(§7). The clustarr half (the CRD and its UI) is clustarr's; this document
is the contract the two share and what cluster-plex does with it.

Owner, 2026-11-16: "Rename the Plex libraries from "Clustarr Movies" and
"Clustarr TV" to "Movies" and "TV Shows". Add a mechanism for managing
"Hubs" within the libraries - including collections, sorting, and
everything available from the provided Plex Web UI image. We should also be
able to control the "Library Recommended", "Home", and "Friends' Home"
options directly from the collection UI." The image was Plex Web's "Manage
Recommendations": per library an ordered, drag-sortable list of hubs, each
with three checkboxes, and "Reset Customization".

## 1. A library can be renamed

`plex.libraries[].formerNames` (config file and chart value) lists the
titles a library had. Each provisioning pass, per library:

| Sections found | What happens |
| --- | --- |
| one titled `name`, none of its type under a former name | as before |
| none titled `name`, exactly one of its type under a former name | renamed in place, then as before (agent, settings) |
| none titled `name`, none under a former name | created, as before |
| one titled `name` and one of its type under a former name | conflict |
| none titled `name`, two or more of its type under former names | conflict |

A conflict is logged, raises `clusterplex_library_agent_drift{library}`,
and nothing of the library is written in that pass: no rename, no create,
no agent switch, no settings, and its section key is not reported to the
projection (which of the sections is the library is a person's to say).
A section under a former name but of another type is not the library.

The rename is `api.Client.RenameSection`: `PUT /library/sections/<key>`
with `name`, and the section's own `agent`, `scanner`, `language` and one
`location` per folder sent again, as Plex Web's edit does (PMS refuses an
edit without `agent`; python-plexapi's `LibrarySection.edit` sends `agent`
and whatever is edited). `metadataAgentProviderGroupId` is sent too when
the section is already on the library's configured agent, as
`SetSectionAgent` sends it, and left out otherwise so the rename never
moves a library between agents.

Whatever finds a library by title takes a former title too
(`provision.Config.SectionsTitled`: the sections of exactly that title,
else, when the title is a configured library's name or former name, the
sections of that library's type under any of its names):

- a PlexCollection's `spec.library` (immutable, so "Clustarr Movies" stays
  in every existing resource) and a PlexHubLayout's;
- a non-holder pod's fallback from library names to section keys
  (`provisionedKeys`);
- the seeder's library filter (`Config.LibraryTitles`), so a file seeds
  before the rename as after it.

The projection owns sections by key, which a rename keeps.

## 2. The contract: PlexHubLayout

`plexhublayouts.catalog.clustarr.io/v1alpha1`, namespaced, one per library.
The spec is the UI's; the status is cluster-plex's alone, by server-side
apply under field manager `cluster-plex`. No finalizer. cluster-plex reads
it as unstructured through its own mirror structs
(`pkg/plex/collections/hubs.go`), as it reads PlexCollection: it imports
none of clustarr's code.

```yaml
metadata:
  annotations:
    catalog.clustarr.io/hubs-reset: "2026-11-16T20:00:00Z"   # optional nonce
spec:
  library: Movies                     # the section's title, or a former one
  hubs:                               # optional, at most 100: the wanted order
    - identifier: movie.recentlyreleased   # exactly one of identifier,
      libraryRecommended: true             # collection, collectionTitle
      home: false
      friendsHome: false
    - collection: a24                 # a PlexCollection's name, same namespace
      libraryRecommended: true
      home: true
      friendsHome: true
    - collectionTitle: Studio Ghibli  # a Plex collection no resource manages
      libraryRecommended: true
      home: false
      friendsHome: false
status:
  observedGeneration: 3
  sectionKey: "1"
  resetHandled: "2026-11-16T20:00:00Z"
  hubs:                               # Plex's list, in Plex's order, at most 200
    - identifier: custom.collection.1.16811
      title: A24                      # cut to 256
      kind: collection                # builtin | collection
      collection: a24                 # the PlexCollection holding ratingKey, if any
      ratingKey: "16811"              # a collection hub's
      libraryRecommended: true
      home: true
      friendsHome: true
    - identifier: movie.recentlyreleased
      title: Recently Released Movies
      kind: builtin
      libraryRecommended: true
      home: false
      friendsHome: false
  conditions:
    - type: Ready
      status: "True"
      reason: Synced
      message: Plex's hubs match the layout
      lastTransitionTime: "2026-11-16T20:00:05Z"
      observedGeneration: 3
```

`title`, `collection` and `ratingKey` are left out when empty; the three
booleans, `identifier` and `kind` are always written. `sectionKey`,
`resetHandled` and `hubs` are absent until first known.

`Ready` is True only with reason `Synced`. False reasons: `LibraryNotFound`
(none or several sections of the title), `CollectionNotReady` (a
`collection` whose PlexCollection does not exist or has no
`status.ratingKey` yet), `CollectionNotFound` and `CollectionAmbiguous` (a
`collectionTitle`, matched in any case), `UnknownIdentifier` (an
`identifier` Plex does not list for the library), `InvalidEntry` (none or
several of the three stated, the same hub twice, a PlexCollection of
another library, an unreadable spec), `Conflict` (an older layout of the
same library), `PlexUnavailable` (any PMS error; an unclaimed server lists
no hubs to manage).

## 3. Semantics

- **Listed hubs first, in spec order; the rest after them in Plex's
  relative order, their visibility untouched.**
- A listed hub's three flags are written when they differ. A collection
  entry whose hub does not exist gets one made, promoted as the entry says
  (even nowhere), then ordered.
- A collection's hub is `custom.collection.<sectionKey>.<ratingKey>`.
- **The fewest moves.** The wanted order of every hub is compared with
  Plex's; the hubs already in the wanted relative order (a longest such
  run) stay, and each other hub is moved once, behind the hub it follows
  (`PlanMoves`). An order that already holds sends nothing.
- **A reset** is asked for by a new value of the annotation: Plex's "Reset
  Customization" for the section, once, before the layout is applied on
  top; `status.resetHandled` records the honoured value. The value is a
  nonce: any non-empty value different from the recorded one is honoured.
- **A collection a layout lists takes its visibility from the layout.**
  The PlexCollection syncer skips its own `spec.visibility` for a
  collection a PlexHubLayout of its namespace lists by `collection`
  (`HubController.Lists`, `Previous.HubLayout`). A collection no layout
  lists behaves as before.
- An entry removed from the spec is left as Plex has it. Deleting the
  layout changes nothing in Plex.
- **When:** a layout as it is added, when its generation or reset
  annotation changes; every layout when a PlexCollection gains, loses or
  changes its `status.ratingKey`, every 10 minutes, and after PMS restarts.
  Never while this pod's Plex is not serving (retried every 15 s). Lease
  holder only, behind `plex.clustarr.enabled`, started with the collections
  controller. It waits for the CRD and for its RBAC (a chart older than the
  image) as the collections controller does.
- **Cost:** the section list is read once and kept (dropped at a PMS
  restart, when the library is not found, and when a section's hubs answer
  404). An idle pass is one `GET /hubs/sections/<key>/manage`, no write to
  Plex and no status write (the status is compared first).

## 4. Rulings where the brief was silent

1. **An entry that cannot be resolved is skipped; the rest are applied.**
   `Ready` is False with the first problem's reason and every problem in
   the message. A layout naming a collection still `Waiting` in clustarr
   would otherwise freeze the whole library's order for days.
2. **A `collectionTitle` entry costs one more GET** per pass (the
   library's collections): a collection with no hub yet is not in the
   managed list, and matching titles among existing hubs alone could pick
   the wrong one of two.
3. **One layout per library is enforced**: a newer layout of the same
   `spec.library` (in any case) or the same recorded `sectionKey` is
   `Conflict` and changes nothing.
4. **A `collection` entry's PlexCollection must be of this library**
   (`InvalidEntry` otherwise): a hub is not made for another section's
   collection.
5. **The reset nonce is not parsed.** Any new non-empty value resets.
6. A reset Plex refuses is not recorded and is tried again next pass.
7. `status.hubs` beyond 200 is cut, and the `Ready` message says how many
   Plex lists.
8. When a layout stops listing a collection, the collection's own
   `spec.visibility` returns at that collection's next sync (within 10
   minutes); nothing wakes it sooner.
9. Events: `Applied` (Normal) when a pass wrote to Plex, and a Warning
   with the reason when `Ready` turns to a new False reason.
10. In a library-rename conflict the library's section key is withheld
    from the projection (§1).
11. `DeleteManagedHub` exists in `pkg/plex/api` and nothing calls it: the
    contract never removes a hub.

## 5. The requests

All under the holder's own PMS (`pkg/plex/api`):

| Operation | Request |
| --- | --- |
| list sections | `GET /library/sections/all` |
| rename a library | `PUT /library/sections/<key>?name=<new>&agent=<its agent>&scanner=<its scanner>&language=<its language>&location=<path>[&location=...][&metadataAgentProviderGroupId=<id>]` |
| list a library's hubs | `GET /hubs/sections/<key>/manage` |
| list a library's collections (`collectionTitle` only) | `GET /library/sections/<key>/collections` |
| a hub's title Plex left out | `GET /library/metadata/<ratingKey>` |
| make a collection's hub | `POST /hubs/sections/<key>/manage?metadataItemId=<ratingKey>&promotedToRecommended=<0\|1>&promotedToOwnHome=<0\|1>&promotedToSharedHome=<0\|1>` |
| set a hub's visibility | `PUT /hubs/sections/<key>/manage/<identifier>?promotedToRecommended=<0\|1>&promotedToOwnHome=<0\|1>&promotedToSharedHome=<0\|1>` |
| move a hub | `PUT /hubs/sections/<key>/manage/<identifier>/move?after=<identifier>`; first place: no query |
| reset | `DELETE /hubs/sections/<key>/manage` |
| remove one hub (unused) | `DELETE /hubs/sections/<key>/manage/<identifier>` |

## 6. As built

- `pkg/plex/api`: `ManagedHub.Title`, `MoveManagedHub`,
  `ResetManagedHubs`, `DeleteManagedHub`, `Section.Scanner`,
  `RenameSection`.
- `pkg/plex/provision`: `Library.FormerNames`, the rename in
  `ensureLibrary`, `Config.SectionsTitled`, `Config.LibraryTitles`.
- `pkg/plex/collections`: `hubs.go` (`HubSyncer`, `PlanMoves`, the mirror
  structs), `hubs_controller.go` (`HubController`), `SectionFinder` on both
  syncers, `Previous.HubLayout`, `Controller.HubLayouts`.
- `cmd/manager/collections.go`: both controllers started by
  `collectionsLoop`; subsystem `collections.hubs`.
- Chart: `plex.libraries[].formerNames`; the `clustarr-reader` Role grants
  `get`, `list`, `watch` on `plexhublayouts` and `patch` on
  `plexhublayouts/status` with `plex.clustarr.enabled`. The RBAC lives in
  this chart, not clustarr's.

## 7. Not proven against a server

Everything here ran against the fake PMS (`fakepms_test.go`) only. The
recorded, known-good calls are the managed-hub list, create and visibility
update (collections, talos). To check on a rig, on a claimed server:

1. `PUT /library/sections/<key>` with `name` and the section's fields
   again renames it and keeps its agent, group, locations and settings.
2. `PUT .../manage/<identifier>/move?after=<identifier>` and the same
   without a query (first place) reorder a built-in and a collection hub,
   and `GET .../manage` returns the hubs in the order Plex Web shows them.
3. `DELETE .../manage` is "Reset Customization" and removes the
   collection hubs.
4. A hub made by `POST .../manage` is listed as
   `custom.collection.<sectionKey>.<ratingKey>` and where (assumed: last).
5. A hub is made with all three flags `0` without error.

## 8. The recommended entry (2026-12-30)

Owner, 2026-12-29: "Can we manage the position on home for *all*
recommended and apply to each collection instead of adding entries for each
generated recommended collection?", then "Go ahead with the new field as
well as the recommended placement for recommended. The result should be a
combined \"Hub\" for each library i.e \"Recommended Movies\",
\"Recommended Shows\", etc". The recommender makes a collection a person
and a row, and they come and go with every turn, so no list of names in a
layout stays true. clustarr's half is its hub-layouts design, §6.

**The contract.** A `spec.hubs` entry is now exactly one of `identifier`,
`collection`, `collectionTitle` and `recommended: true`, and a layout holds
the last at most once. `status.hubs[]` gains `recommended` (bool, left out
when false).

**What it stands for.** Every PlexCollection of the layout's namespace and
library that is the recommender's and holds a Plex collection with a
managed hub. The recommender's are told from the resource, never from a
title (`HeldCollectionOf`): one with `spec.recommended` (a person's own,
made by hand or from an `everyone` declaration), and one labelled
`clustarr.io/recommend-family` (a row), whose parent is its controller
owner of kind PlexCollection. A declaration for everyone holds no Plex
collection and so stands nowhere.

**The order inside.** Each person's own collection, oldest first (name
breaks a tie), each followed by its rows in the order its
`status.recommended.rows` names them, then any row the parent does not
name, by name (`HubSyncer.recommended`). A row whose parent is gone or in
another library comes last, by name.

**A place only.** The targets take the entry's place in the listed order,
one after another, and each is wanted as Plex has it: no visibility request
is made for them, the entry's three booleans are not read (clustarr's CRD
refuses one that is on), and `HubController.Lists` does not answer for
them, so the collection sync goes on applying each collection's own
`spec.visibility`. The moves are `PlanMoves`' as for any listed hub.

**Rulings.** (1) A recommender collection named by a `collection` entry is
that entry's, wherever it stands, and takes its visibility from it as any
listed collection does. (2) A collection with no hub yet is left out of
the pass; its hub is made by the collection sync and it is placed on the
pass that follows (a ratingKey change wakes one). (3) A second
`recommended` entry is skipped with `InvalidEntry` ("the recommended
collections are listed once") and the rest apply. (4) Without the entry
nothing changes: the recommender's hubs keep Plex's order after the listed
ones. (5) `status.hubs[].recommended` is true for every recommender's hub
whether or not the layout lists the entry, so the ui can show them as one
row either way.

**As built.** `pkg/plex/collections/hubs.go` (`HubEntry.Recommended`,
`HubEntry.group`, `HubStatus.Recommended`, `HeldCollection.Recommended`,
`Parent`, `Rows`, `HeldCollectionOf`, `HubSyncer.recommended`, the group's
targets in `sync`, the mark in `report`), `hubs_controller.go` (the pass
builds its held collections with `HeldCollectionOf`). No chart or RBAC
change. Tests (`hubs_test.go`, each falsified):
TestHubLayoutPlacesEveryRecommendedCollectionWhereTheRecommendedEntryIs,
TestHubLayoutLeavesTheRecommendedCollectionsUnlistedWithoutTheEntry,
TestARecommendedCollectionWithAnEntryOfItsOwnIsThatEntrys,
TestHubLayoutRefusesTheRecommendedEntryTwiceOrBesideAName,
TestHeldCollectionOfReadsWhichCollectionsAreTheRecommenders.

**Not proven against a server.** No write: the kind rig runs no
cluster-plex and the Plex rig cannot be claimed (§7), so the first real
moves are talos's. Read-only, 2026-12-30: `HubSyncer.Sync` at `3f6094d` on
talos's Plex, layouts and collections through a `HubPMS` that reads the
server and keeps every write to itself. With the layouts as they are: no
write in sections 3, 4 and 36, and 8, 7 and 8 hubs marked. With the entry
second: 8, 7 and 8 moves, order only, no visibility request, the
recommender's hubs in one block after Recently Added. An older cluster-plex reads the entry as one that names
nothing and skips it with `InvalidEntry`; the schema must hold
`status.hubs[].recommended` before this build writes it (server-side apply
refuses a field the schema does not declare), so clustarr's CRD goes on
first.

**On talos (2026-12-30).** `3f6094d` on the three Plex pods at 04:30Z
(owner: "Deploy all now"). With the layouts as they were it moved nothing
and marked 8, 8 and 7 hubs. The entry went in second in `movies`,
`tv-shows` and `anime` at 04:36:17Z: each read "applied to Plex: order"
within six seconds, and `GET /hubs/sections/{3,4,36}/manage` has the
recommender's hubs in one block at places 1 to 7, 1 to 7 and 1 to 8 after
Recently Added, with every hub promoted where its collection's
`spec.visibility` says. So the move (§7, item 2) holds on a claimed server
for collection hubs.

**One title in a library, and the recommender (checked, not built).** The
owner also wanted each person's own collection to read alike ("Recommended
Movies"), and, told that `firstHolder` gives a title in a library to the
oldest PlexCollection, said "Check Plex first, then build". Checked on the
shared rig's unclaimed PMS 1.43.5 with a throwaway library of four matched
films, by the calls the sync makes (`TestLiveANormalCollectionIsItsTitle`):
two normal collections made under one title have two rating keys and one
list of members (each lists the other's films), and `PUT
/library/sections/<key>/all?type=18&id=<ratingKey>&title.value=<a held
title>` is a 409. So the rule is Plex's and nothing was built: with one
title every person's picks would be one list. What does stay apart is two
smart collections of one title, and a smart filter may name films by a
comma list of guids (`type=1&guid=<a>,<b>`), which Plex shows in its own
sort order, not the order given. That would be a different recommender
collection (a filter, not members; no ranking in Plex) and is the owner's
to decide.

