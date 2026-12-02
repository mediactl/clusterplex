# Pushed item extras: what no metadata agent can set, told once and put back after every refresh

**Status:** built 2026-12-02 (owner: "Design and implement the best strategy to push non
metadata agent data to our Plex items on refresh"). Not yet deployed; see "As built".

## Intent

Plex keeps some of an item's data where no metadata agent can reach it. A custom provider
may answer `rating` and `audienceRating`, and PMS still leaves `metadata_items.rating` and
`audience_rating` NULL and **sets both back to NULL at every metadata refresh of the item**
(stock PMS 1.43.5.11079, 2026-11-27). Those two columns are the only ratings Plex sorts a
library, a smart collection or its Top Rated hub by.

Until now cluster-plex read the ratings out of clustarr's Movie and Series resources and
wrote them in a pass over every section every 10 minutes. That has two faults:

- an item Plex refreshed shows no rating, and sorts last, for up to 10 minutes;
- cluster-plex reads another product's custom resources to do it, and carries that
  product's rule for which rating source is which.

The owner's direction (2026-12-02) is that cluster-plex stands alone as "Plex on
Kubernetes" and knows nothing of clustarr: whoever has data for Plex **pushes it to an API
cluster-plex owns**, and cluster-plex keeps durable state of what it was told. This is the
first slice of that direction: the item data a refresh erases.

## Goals

- An item's sortable ratings are back within seconds of Plex finishing a refresh of it.
- Plex keeps them while the pusher is down, restarting or unreachable.
- cluster-plex reads no rating from a clustarr resource, and holds no rule about rating
  sources.
- The API is in Plex's vocabulary (guids, item types, `rating`, `audienceRating`) and names
  no pusher.

## Non-goals

- **Labels.** Plex keeps a label across a refresh, so there is nothing to put back. They
  are also part of each file's stamped item key (`plexproject.Item.Key`), so taking them
  out of the file apply would re-apply every file of every labelled item once. They move
  to this API with the library push, when the chain apply changes anyway.
- **Streams, markers and subtitle sidecars.** They hang off a media file, a refresh does
  not touch them, and they move with the files.
- The Movie, Series, Episode and MediaFile reads the projection still needs. Later slices.
- The two rating images (`at:ratingImage`); the badges come from the provider's `Rating`
  tags as before.

## Anti-goals

- A callback from the provider's answer. PMS asks the provider *before* it writes the item
  and erases the ratings at the end, so anything written on the provider's request is
  erased by the refresh that asked.
- A second copy of the truth that can only be rebuilt by hand: the pusher can always send
  everything again, and cluster-plex can tell it when that is needed.

## Approaches

1. **Keep what was told; put it back when Plex says the refresh ended** (chosen). The
   pusher sends an item's extras when they change. cluster-plex stores them in its own
   schema in Plex's database and writes them onto Plex's rows at three moments: when told,
   when Plex's notification stream reports the item's refresh finished, and in the
   existing 10-minute pass as the backstop. The refresh is seen by the only party that can
   see it end, and the data is already at hand.
2. **Ask at refresh time.** cluster-plex sees the refresh end and asks the pusher for the
   item's extras. No durable state, but Plex's ratings then depend on the pusher being up
   at that moment, cluster-plex must know where the pusher is and how to ask it, and the
   direction of the dependency is the one being removed.
3. **Push from the provider's handler.** The pusher sends extras whenever PMS asks it for
   the item. It races the refresh it is part of (the anti-goal above) and still needs a
   delay or the durable state of approach 1 to be right.

## The API

One route on the manager's HTTP port (8080, the `<fullname>-workers` Service), served by
every pod: the state is in the shared database.

```
PUT /api/v1/items?source=<name>[&replace=true]
X-Plex-Token: <a token this server accepts>

{"items": [{"ratingKey": "0b9c…", "type": "movie",
            "guids": ["tv.plex.agents.custom.example://movie/0b9c…", "plex://movie/5d77…"],
            "rating": 8.7, "audienceRating": 8.3}],
 "delete": ["3f1a…"]}
```

An item is **the metadata document a provider answers for it, cut down to what finds its
rows and extended with what Plex takes from no provider** (owner, 2026-12-02: "a simple
extension of the metadata endpoint", and "individual payloads"). The names are the
provider's and Plex's own.

- `source` names the pusher's own set (`[a-z0-9-]{1,63}`, default `default`). Two pushers
  never see or prune each other's items.
- `ratingKey` is the provider's key for the item, opaque here (at most 128 bytes).
- `type` is `movie` or `show`.
- `guids` are the guids a Plex row of the item may carry (1 to 8): the guid the provider
  answers, and any other form a row may still hold. A row is the item's when its guid,
  less any `/edition/<title>`, is one of them and its type matches. A guid two items name
  goes to the one that lists it earlier, then the lower `source`, then `ratingKey`.
- **Every other field is told on its own.** Absent, it is not told: the store keeps what
  it holds of it, and a row's column nobody was ever told of is left as Plex has it. Null
  says the item has none. So a pusher that knows one kind of extra sends that kind, and a
  later kind (markers, labels, images) is one more optional field.
- `rating` and `audienceRating` are points out of ten, kept to one decimal; null or 0 is
  none, which Plex's row holds as NULL.
- `delete` forgets items by `ratingKey`. `replace=true` forgets every item of the source
  the request does not carry: the full re-sync. A forgotten item's rows keep what they
  hold.

The answer:

```
{"source": "…", "previous": 41, "revision": 42,
 "stored": 1, "unchanged": 0, "deleted": 1, "applied": 2}
```

`revision` counts the source's writes that changed something; `previous` is what it was
before this one. A pusher remembers the `revision` of its last answer, and a `previous`
that differs means the store is not what it last left (the database was restored, or
another pusher uses its source): it sends everything again with `replace=true`. `applied`
is how many of Plex's rows changed; a write is stored even when the apply after it fails
(the backstop pass applies it), and the answer then carries `applyError`.

Errors: 400 names the item and what is wrong with it, and nothing of the request is
stored; 401 a token the server does not accept; 503 no library database.

The token is the server's own (compared without asking Plex), else one PMS answers a
library listing for, as `/api/v1/scan` checks its caller. The port is not reachable from
outside the cluster.

## State

`clusterplex.item_extras (source, id, item_type, guids text[], critic int, audience int,
updated_at)`, primary key `(source, id)`, `id` the item's `ratingKey`, ratings in tenths
(0 none, NULL never told); and
`clusterplex.item_extras_sources (source, revision)`. Created by the manager at its start
(`CREATE ... IF NOT EXISTS`, before the store's first use), beside the guide tables in the
schema it already owns. A write is one transaction under the source's row lock.

## Applying

`plexextras.Store` writes Plex's rows with one statement: the stored items' guids,
each resolved to the one item that wins it, joined to `metadata_items` by guid and type
inside a section, updating only rows whose two columns differ. Three callers:

- **when told**: the handler applies every provisioned section after a write that changed
  something;
- **after a refresh**: the watcher's notification follower already queues a sweep of each
  item Plex finished with (`timeline` state 5), due `SweepDelay` (10 s) after the last
  report of it. That sweep now also applies the stored extras to that one row, and runs
  the section's stuck-thumb repair (`ReconcilePosters`), which needs no pushed data and
  had waited for the 10-minute pass too;
- **the backstop**: the watcher's 10-minute pass applies each section whole. It writes
  nothing when every row is as it should be.

Only provisioned sections are written, as before. The row's lock in PostgreSQL is enough:
the statement sets two columns nothing else writes.

## What leaves cluster-plex

`plexproject.Rating`, `AddRatings`, `ReconcileRatings`; `clustarrobj`'s `CriticRating`,
`AudienceRating` and `ratingsOf`; `status.metadata.ratings` from the field paths the
watcher reads of a Movie and a Series. Which source is the critics' rating and which the
audience's is the pusher's rule now.

## The deploy

Cold: no migration and no dual reading. Until a pusher has told cluster-plex an item, that
item's ratings are whatever Plex holds, and a refresh erases them as it always did; an
empty store writes nothing. The pusher's first full sync puts every rating back. Both
halves go out in one release (cluster-plex is clustarr's subchart).

## Next: the pusher asks for the refresh too

The owner asked (2026-12-02) whether the route should be one the pusher calls to refresh
an item's metadata, carrying the payload. Not as the only carrier: Plex also refreshes
items nobody asked it to (a user's Refresh Metadata, the first refresh of an inserted
row), each erases the ratings, and a rating that drifts daily must not cost a refresh (a
show's re-reads every season and episode). So what is told is kept and put back after
every refresh, whoever asked for it.

What the pusher should own is *when the agent's answer changed*. Today the watcher reads
that from clustarr's resources (`clustarrobj.metadataHash`, `itemHandler`). The next slice
adds an opaque `version` to the item document: cluster-plex stores it and asks Plex to
refresh the item when a later document carries another (never at the first one, which is
the baseline). Declarative, so a restart or a full re-sync refreshes nothing that did not
change. It needs the episodes told as well, and it moves the refresh pacing's input, so
it is a change of its own.

## Left to the builder

- Rate limiting is the pusher's. A request body is capped at 16 MiB.
- No GET: what the store holds is read with SQL.

## As built

- `pkg/plexextras` (the store, the validation, the apply), `cmd/manager/items.go` (the
  route), `clustarrwatch.Watcher.Extras` (the refresh hook and the backstop).
- Proven by tests against a database loaded with Plex's schema: a write, an unchanged
  write, a replace, the guid contest, the edition rows, a refresh erasing and the row put
  back. **Not proven against a server:** that PMS reports a movie's and a show's own row at
  state 5 after every kind of refresh. The sweep it rides has run on talos since
  2026-10-27; where a report is missed the backstop pass is the 10 minutes it was.
- clustarr's half is its ADR-0027.
