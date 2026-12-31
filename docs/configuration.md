# Configuring the manager

The manager reads its settings from three places. Later sources win:

1. `/etc/clusterplex/config.yaml`, or the file named by `--config`
2. environment variables
3. command-line flags

Run `manager --help` for the full list of flags. Every flag has an environment
variable: replace the dashes with underscores and prefix it with
`CLUSTERPLEX_`, so `--probe-port` reads `CLUSTERPLEX_PROBE_PORT`. The two
exceptions are `--pod-name` and `--pod-namespace`, which read the unprefixed
`POD_NAME` and `POD_NAMESPACE` that the downward API sets.

A small example:

```yaml
probe-port: 8080
plex-dir: /var/lib/plexmediaserver/Library/Application Support/Plex Media Server

plex:
  preferences:
    - name: FriendlyName
      value: Cluster Plex
```

## Logging

Every cluster-plex process -- the manager, the proxy, the two workers, the
maintenance Job and the guide-build Job -- writes one JSON record per line,
clustarr's contract (`docs/superpowers/specs/2026-11-10-structured-logging-design.md`;
clustarr's `docs/observability.md` describes the record): `time`, `level`
(`TRACE`..`FATAL`), `msg`, `service.namespace` (`cluster-plex`), `service.name`
(`manager`, `proxy`, `video-worker`, `remux-worker`, `maintenance`,
`guide-build`), `service.version` (the build), `service.instance.id` (the
pod), `subsystem` (the unit that wrote the line: `supervisor`, `livetv.guide`,
`proxy.router`, `client-go`, ...; the table is `pkg/logging/subsystems.go`),
`err` for an error, and `trace_id`/`span_id` inside a span.

The knob is the `logging:` section of `config.yaml`, which every process
re-reads every 10 seconds, so a level set there reaches a running pod with no
restart. In the chart it is `global.logging` -- the one knob shared with
clustarr's chart when cluster-plex is its subchart -- overridden key by key by
the chart's own `logging`, the two `subsystems` maps merged:

```yaml
global:
  logging:
    level: info          # trace | debug | info | warn | error | fatal
    format: json         # json | text (text is for a terminal, never a pod)
    addSource: false
    subsystems:
      livetv: debug      # covers livetv.guide, livetv.converge, ...
      pms: warn          # Plex's own lines (below)
```

The `--log-level`, `--log-format`, `--log-add-source`, `--log-subsystem-level
name=level` and `--log-config` flags, and `LOG_LEVEL`/`LOG_FORMAT`, are the
same knobs for a local run; the file wins over a flag that was set, which
wins over the environment.

### Plex's own log files

Plex writes its logs to files under `<plex-dir>/Logs` (`Plex Media
Server.log`, the scanner's, the tuner's, the DLNA server's, the
transcoder's, and the plugins' under `PMS Plugin Logs/`). The manager reads
them (`pkg/plex/logs`): every line becomes a record of the file's subsystem
-- `pms`, `pms.scanner`, `pms.tuner`, `pms.dlna`, `pms.transcoder`,
`pms.plugin` with `plugin` the bundle id -- carrying Plex's own time, level
(`VERBOSE` as TRACE, `WARNING` as WARN, `CRITICAL` as ERROR), `thread`, `req`
(the `Req#` id) and `file`; continuation lines (a query, a stack trace) fold
into the record before them; an `X-Plex-Token` in a URL is redacted. Plex's
stdout and stderr are `pms.stdout` and `pms.stderr`, and the PostgreSQL
shim's own lines on them are `shim` at their level. So `subsystems: {pms:
debug}` turns Plex's DEBUG lines on live, independent of Plex's `logDebug`,
which only decides what reaches the file.

What is kept and what is deleted: `LogNumFiles` is forced to `1`, so Plex
keeps one rotated copy of each file beside the live one; the manager deletes
a rotated file the moment it has read it to its end, a live file nothing has
written to for 24 hours once drained, and at each Plex start what the
previous process left. The `plex-logs` emptyDir is capped at 1Gi as the hard
stop. Plex Web's "Download logs" zip therefore carries only the live files and
at most one rotated copy each; the history is in the log store, with the
filters the files never had (`subsystem:pms.tuner level:ERROR`,
`req:b5`, `trace_id:...`).

## Plex preferences

Plex keeps its settings as attributes of a single element in `Preferences.xml`.
The manager writes the preferences you declare into that file before it starts
Plex on the leader, because Plex reads the file once at startup.

Declare them in the config file as a list of name and value pairs:

```yaml
plex:
  preferences:
    - name: FriendlyName
      value: Cluster Plex
    - name: LogVerbose
      value: "0"
```

It is a list rather than a map because the config loader lowercases nested map
keys, which would turn `FriendlyName` into `friendlyname`. Plex preference
names are case sensitive, so the setting would be silently lost.

The same preferences can come from the environment or the command line. The
text after the environment prefix is the preference name, used exactly as
written:

```bash
CLUSTERPLEX_PLEX_PREFERENCE_FriendlyName="Cluster Plex"
manager --plex-preference FriendlyName="Cluster Plex" --plex-preference LogVerbose=0
```

### What the manager does and does not touch

Preferences you declare are enforced on every start. If someone changes one of
them in the Plex user interface, the next restart puts your value back. That is
the point: the declared set is the desired state.

Every attribute you do not declare is carried across untouched. This matters
more than it sounds. The live file holds the server identity and the plex.tv
authentication token, none of which the manager could regenerate. The file is
merged, never rewritten from scratch, and it is written atomically so a crash
partway through cannot leave Plex with half a configuration file.

When nothing has changed, the manager does not write the file at all.

### The server identity

Plex identifies itself to clients and to plex.tv with an ID it derives from
`MachineIdentifier`. Every pod mounts the same Plex state volume, so the
identity is already the same everywhere and already survives a failover. What
pinning adds is reproducibility: rebuild the cluster, or lose the volume, and
clients still see the server they know rather than a new one.

Pin it with a UUID:

```yaml
plex:
  machine-identifier: 9c67996e-8b08-44b9-9c83-a6d317322a2d
```

or `--plex-machine-identifier`, or `CLUSTERPLEX_PLEX_MACHINE_IDENTIFIER`.

Setting this on a server that already has an identity **changes** it. Clients
see a new server and the plex.tv claim is lost. To adopt the identity you
already have rather than replace it, read it from the running leader first:

```bash
kubectl debug -n media <leader> -q -i --image=busybox:1.37-musl --target=plex -- sh -c \
  'grep -o "MachineIdentifier=\"[^\"]*\"" \
   "/proc/1/root/var/lib/plexmediaserver/Library/Application Support/Plex Media Server/Preferences.xml" | head -1'
```

The image has no shell of its own (it is built `FROM scratch`), so this runs
busybox in an ephemeral container beside the `plex` container and reads the
file through that container's root, `/proc/1/root`. An image built with
`make docker-build DOCKER_TARGET=debug` carries busybox itself, and there
`kubectl exec` works as usual.

`ProcessedMachineIdentifier` is the value clients actually see, and it is
rejected if you try to set it. Plex derives it from `MachineIdentifier`
deterministically but with a salt that cannot be reproduced outside Plex, so
the only way to get a correct one is to let Plex generate it. Plex also never
recomputes it once written, so whenever the manager changes
`MachineIdentifier` it deletes the derived value, and Plex regenerates a
matching one on the next start.

### Claiming the server and sharing its token

The server's plex.tv token, `PlexOnlineToken`, lives in the one
`Preferences.xml` every pod mounts, so every pod accepts it. Plex writes it
there when the server is claimed; the manager can do the claiming too, as
Plex's own image does with `PLEX_CLAIM`:

- **Claim or re-claim.** Get a code from <https://plex.tv/claim> (it lasts
  about four minutes and works once), put it in the Secret the StatefulSet
  reads `CLUSTERPLEX_PLEX_CLAIM` from (`plex-claim`, key `claim`, in the
  kustomize install; `plex.claimSecret` in the chart), and restart the
  pods. Before Plex starts, the manager exchanges the code with plex.tv as
  the server's `ProcessedMachineIdentifier` and writes the token into
  `Preferences.xml`. It does so when the file has no token, or -- with a
  token Secret, which records a hash of each code spent -- when the code
  is not the one last spent, so a new code replaces a revoked token. The
  exchange runs under the preferences lock: of pods starting together, one
  spends the code. A refused exchange (an expired code) is logged and Plex
  starts with the token it had. Delete the claim Secret afterwards; a spent
  code is harmless but useless.
- **Read clustarr's library store.** A clustarr since its ADR-0024 keeps
  MediaFiles and Episodes as rows in Postgres (its "library store"), not as
  custom resources, and the watcher reads them there
  (`pkg/clustarrlib`: the tables `library.mediafile`, `library.episode`,
  `library.head` and `library.change` are the contract between the two
  repositories). `plex.clustarr.library.secretName` names a Secret in this
  release's namespace holding the store's address under `key` (default
  `uri`); the manager takes it as `CLUSTARR_LIBRARY_DSN`. Give it a role
  that may only read. With it set the clustarr-reader Role lists only
  Movies and Series; unset, the watcher reads all four kinds from the
  apiserver, which only a clustarr before that ADR serves.
- **Share it with clustarr, and hold every replica to it.**
  `plex.clustarr.tokenSecret` names a Secret in `plex.clustarr.namespace`
  holding the server's plex.tv account: `token` (the key clustarr's Plex
  watchlist ImportList reads through its `secretRef`), `username` and
  `email` -- `PlexOnlineToken`, `PlexOnlineUsername` and `PlexOnlineMail`.
  While the Secret is absent, or holds no token, the lease holder writes
  the file's account into it (one pod holds the lease at a time, so the
  first lease holder's), checked every minute. From then on **the Secret is
  the master copy** (since 2026-10-07; before, the file was): every pod
  forces the Secret's account into `Preferences.xml` before Plex starts, so
  every replica starts signed in as the same account, and the lease holder
  puts it back whenever the file drifts -- a sign-in through Plex Web lands
  in the file and is undone within a minute. An empty field is never
  forced: one the Secret lacks is filled from the file. To change the
  account, edit or delete the Secret (deleting it lets the next check take
  the file's), or spend a new claim code, which replaces the token in both
  and lets the new account's username and email fill in from the file. The
  manager may `get` and `update` that one Secret and `create` Secrets
  there; it never lists or watches them. The kustomize clustarr component
  grants the name `plex-token`; another name needs its Role edited to
  match.
- A Plex already running keeps the account it read until it restarts: a
  sign-in through Plex Web changes that one process until its next start,
  when the Secret's account is forced back; a claim through
  `CLUSTERPLEX_PLEX_CLAIM` restarts them all anyway.

### Settings the manager refuses

Besides `ProcessedMachineIdentifier` above, names that are not valid XML
attribute names are rejected, as is a `MachineIdentifier` that is not a UUID.
All of these fail at startup rather than at the first leader election, so a
typo never reaches Plex.

### Settings the architecture fixes

Some settings have exactly one correct value here, and the wrong one fails as
something else entirely — as mysterious load, or as remote access that simply
does not work. Those are written by the manager on every start and **refused as
configuration**: declaring one fails startup with a message naming what to set
instead. They are not defaults to be overridden.

| Setting | Value | Why it is not yours to choose |
| --- | --- | --- |
| `ButlerTask*` (15 of them) | `0` | Each Plex process runs its own copy of the scheduler with no knowledge of the others, so every pod would analyse the same media and hit the same rate-limited providers at once. The work is scheduled as Kubernetes CronJobs instead and handed to one pod per library. |
| `PublishServerOnPlexOnlineKey` | `0` | Every pod runs under one server identity. If each published itself, the last to check in would own the plex.tv record and clients would be handed a pod that only sometimes answers. |
| `ManualPortMappingMode` | `1` | Disables UPnP and NAT-PMP. Otherwise Plex asks the router to forward a port straight to a pod address, routing around the proxy and the load balancer together. |
| `FSEventLibraryUpdatesEnabled`, `FSEventLibraryPartialScanEnabled`, `ScheduledLibraryUpdatesEnabled` | `0` | The two ways Plex starts a scan nobody asked for. Every pod mounts the same media on the same paths, so each would watch the same tree, wake on the same event and scan it into the same library at once — and Plex's scanner assumes it is the only one running. The `refresh` maintenance task replaces them, fanned out to one pod per library. |
| `GenerateIntroMarkerBehavior`, `GenerateCreditsMarkerBehavior`, `GenerateAdMarkerBehavior`, `GenerateBIFBehavior`, `GenerateVADBehavior`, `GenerateChapterThumbBehavior`, `LoudnessAnalysisBehavior`, `MusicAnalysisBehavior` | `never` | Plex is a UI and API: clustarr probes the media and detects intros and credits, and the analysis is seeded (ADR 0006). A behaviour at `scheduled` runs in Plex's maintenance window whatever the `ButlerTask*` switches say — plex-2 ran loudness analysis over 11,922 audio tracks and sonic analysis that way with all of them off (2026-10-01). The provisioner also turns off each provisioned library's own switches (`enableBIFGeneration`, `enableIntroMarkerGeneration`, `enableCreditsMarkerGeneration`, `enableAdMarkerGeneration`, `enableVoiceActivityGeneration`, `enableLoudnessAnalysis`), which a library falls back to if one of these is ever reset. |
| `MarkerSource` | `cloud` | Only online markers, never local detection, so credits detection cannot run on a pod even if its behaviour is turned back on. |
| `TranscoderCanOnlyRemuxVideo` | `0` | Plex may convert video (owner, 2026-10-26). It was `1` from 2026-10-01, since squasharr made the files playable, but Plex for iOS asks Live TV for a video transcode (`directPlay=0&directStream=0`) even on the LAN at original quality, and every such tune was refused with decision 4010. A conversion runs on the CPU of the pod's node, so any client that cannot copy a stream costs a real-time transcode, library playback included. Written on every start, so a value set by hand in the Plex UI does not linger. |
| `RelayEnabled` | `0` | A relayed connection is capped, so Plex would have to transcode the video down to fit it on the pod's CPU: the relay stays off, and a client that cannot reach the server fails to connect. |
| `allowMediaDeletion`, `autoEmptyTrash` | `0` | clustarr owns the files. A Plex user deleting one goes behind its back, and emptying the trash automatically after a scan that met a stalled NFS mount deletes the items whose files only looked missing. The `empty-trash` maintenance task still empties it deliberately. |
| `allowedNetworks` | *refused, not set* | It grants access **without authentication** by client source address, and Plex never sees one here: it runs in its own network namespace behind the in-pod L4 proxy, so every request arrives from the pod end of the veth. A range covering the link drops authentication for everyone who reaches the proxy; any other range matches nothing. |
| `customConnections` | `plex-external-url` | It has to match the address the proxy actually serves, which only that setting knows. |

`allowedNetworks` is the one entry that is refused without the manager writing
a value in its place. The others have a correct value here; that one has none,
so picking one would be a behaviour change nobody asked for.

The Butler block covers analysis, thumbnails and metadata refresh, but none of
those discovers files — `ButlerTaskRefreshLocalMedia` refreshes items Plex
already knows about. Scanning has its own two switches, which is why they are
listed separately. Both default off, so forcing them closes a door rather than
changing behaviour.

Turning one of these back on in the Plex web interface does not survive a
restart, which is deliberate: a single pod quietly re-enabling its own scheduler
would show up as unexplained load rather than as an error.

Remote-access publishing being off does not stop remote clients connecting.
plex.tv still hands out `customConnections`; what stops is Plex probing its own
public address and trying to map a port for it.

### Settings cluster-plex chooses

Two settings are cluster-plex's defaults rather than the architecture's
requirements: written on every start under the preferences you declare, so a
value set by hand in the Plex web interface does not linger past a restart,
but yours to declare otherwise (`pkg/plex/prefs/required.go`, `Defaults`).

| Setting | Value | Why cluster-plex chooses it |
| --- | --- | --- |
| `sendCrashReports` | `0` | "Send crash reports to Plex", on by default in PMS. A crash here is in a server whose SQLite is a shim over PostgreSQL and whose helper binaries are wrappers, so a report would describe cluster-plex's bugs to Plex. The uploader is a no-op binary in this image and the bootstrap empties `Crash Reports` before every start, so the switch only decides whether PMS spawns it. |
| `DvrIncrementalEpgLoader` | `1` | PMS's incremental guide loader: hidden, off by default, documented nowhere by Plex. Without it PMS 1.43.5 loads every mapped channel's 14 days whole at each load, a saved channel map's and the daily cloud-guide reload alike (about 30 minutes for 233 channels, each copied into PostgreSQL at the load's rename), so a refresh costs a whole load whatever moved. Turned on 2026-11-04; what it does to that path is read off the first load under it. |

To keep the other value, declare it like any preference:

```yaml
plex:
  preferences:
    - name: sendCrashReports
      value: "1"
```

### Setting the friendly name

Worth calling out, because it is specific to running Plex this way. With no
`FriendlyName` set, Plex names the server after its hostname, which in a
StatefulSet is the pod name. The displayed name would then change every time
leadership moved. The shipped ConfigMap sets it for that reason.

### Advertising an address clients can use

Plex runs in a network namespace of its own ([ADR-0003](adr/0003-isolate-plex-in-a-network-namespace.md)),
where the only addresses it can see are `lo` and its end of the link to the pod,
`169.254.1.2`. Plex enumerates its interfaces and publishes what it finds to
plex.tv, so that link-local address is what it advertises, and no client can
reach it.

This changes less than it sounds. Before the namespace, Plex advertised
`podIP:32400`, which is equally unusable from outside the cluster; anything
in-cluster that follows the advertisement still lands on the manager's proxy,
which holds 32400 in the pod namespace. What it does mean is that Plex's own
advertisement is never the answer for external access, so set the address
explicitly:

```yaml
plex-external-url: https://plex.example.com:443
```

or, in the chart, `plex.externalURL`. The manager writes it into
`Preferences.xml` as `customConnections` on every start. It is a setting of its
own rather than a preference because it has to agree with what the proxy
actually serves; declaring `customConnections` directly is refused. Plex treats
it as an additional connection rather than a replacement, so it is additive and
safe to set.

Several addresses are a comma-separated list, in the order clients should
prefer them, which is the form Plex itself reads for `customConnections`:

```yaml
plex-external-url: https://plex.lan.example.com:443,https://plex.example.com:443
```

plex.tv hands every one to a client, which tries them and keeps the first that
answers, so a server reached by one name from the LAN and another from the
internet advertises both. With only one address advertised, a client that
used the other name had nothing else to switch to: on talos (2026-11-03) the
LoadBalancer address alone was advertised, and a client on the LAN using the
public name went out through Cloudflare and back in.

Use the address clients actually reach — the LoadBalancer in front of the proxy,
or whatever ingress sits in front of that.

**Usually you should not set it at all.** Left empty, the manager reads the
LoadBalancer address of the Service named by `plex-external-service`
(`plex-main` by default; the chart sets it to its client Service, named after
the release and configured under `service`) before every Plex start, and
advertises that:

```yaml
plex-external-service: plex-main
```

Set `plex-external-url` only for an address the cluster cannot see for itself —
a DNS name, an ingress, a certificate — because then that name is the address
rather than whatever the Service happens to hold. An explicit value always wins.

**A written-down address has to be live, not merely well-formed.** Startup checks
the scheme and the host, which a stale address passes. Plex publishes it to
plex.tv, and a client that signs in stops using the address it was given and
switches to the published one — so a stale value works until someone logs in and
then fails on the way back, which looks like the sign-in breaking rather than the
address being wrong. That is the failure reading it from the Service avoids.
Check what plex.tv is handing out:

```bash
curl -s -H "Accept: application/json" -H "X-Plex-Token: $TOKEN" \
  -H "X-Plex-Client-Identifier: diag" \
  "https://plex.tv/api/v2/resources" | jq '.[] | select(.owned) |
    {name, connections: [.connections[] | .uri]}'
```

Note also that plex.tv may publish this as an
`https://<address>.<cert-uuid>.plex.direct:<port>` URI rather than the scheme
written here — an `http://` value on this cluster was handed back as `https`
under a `plex.direct` name. The certificate for that name lives on the Plex pod,
so the address has to reach something that lets Plex terminate its own TLS: an
L4 path. An L7 proxy holding a different certificate, or a plain HTTP listener,
fails the handshake for every client that follows the published connection. This
is the same constraint [ADR-0002](adr/0002-proxy-plex-through-port-redirect.md)
records for the proxy tier, and it applies to anything put in front of Plex.

### A hostname through a Gateway (HTTPRoute)

The chart can also publish Plex on a Gateway API listener, for a browser or
an app typing a hostname: `httpRoute.enabled`, with `httpRoute.parentRefs`
naming the Gateway (name, namespace, and `sectionName` for one listener) and
`httpRoute.hostnames` the names. It routes every path to port 32400 of
`<fullname>-route`, a ClusterIP twin of the client Service the chart renders
with the route (the client Service's `externalTrafficPolicy: Local` would give
the Gateway an endpoint only on the Plex pod's node, and every other node's
Envoy answered "no healthy upstream"), so the listener's own certificate
fronts Plex; name the hostname
in `plex.externalURL` (`https://plex.example.com:443`) so Plex advertises it.
The `plex.direct` connection plex.tv publishes still needs the L4 path above:
the Gateway terminates TLS with its own certificate, which that name's
handshake refuses.

`httpRoute.extraRules` adds rules of your own to the route, rendered verbatim
beside the one to Plex; the Gateway prefers the longer path prefix whatever
the order. clustarr's provider names the hostname in its image URLs when its
ui's external URL is Plex's, so its `/art` must reach the ui there, or every
refresh that downloads an item's images clears them:

```yaml
httpRoute:
  extraRules:
    - matches:
        - path: {type: PathPrefix, value: /art}
      backendRefs:
        - name: clustarr-ui
          port: 8080
```

The chart refuses the route with more than one Plex pod unless
`proxy.enabled`. Through a Gateway every client arrives from the Gateway's own
address, so the client Service's `ClientIP` affinity below would pin all of
them to one pod; and the Gateway does not use that Service's affinity anyway:
Cilium's Envoy balances the route's backend round robin, request by request
(talos, 2026-12-14: the generated cluster sets no `lbPolicy`, and Cilium's
`lb-l7-algorithm` offers only `round_robin`, `least_request` and `random`). A
transcode's segments live on the pod that started it, so a session spread
across pods loses its transcode.

With `proxy.enabled` the route's Service selects the proxy pods instead of
Plex's, and the proxy pins each request to one Plex pod by a consistent hash of
its client (`pkg/mediaproxy.SessionKey`): `X-Plex-Client-Identifier`, then
`X-Plex-Session-Identifier` and `X-Plex-Device-Name`, as headers and then as
query parameters. A play's decision, its transcode's start and the player's
timeline reports all name the device, so they reach one Plex, which makes the
play's session from whichever comes first. Keyed by the transcode's own ID
instead, the start and the timeline landed on two pods and the play counted
twice (talos, 2026-12-15). A segment request names only its transcode, in the
`/:/transcode/.../session/<id>/` path, with no Plex headers at all; the proxy
that placed the start remembers where it put the transcode, and any other asks
each pod's manager which Plex runs it (as it does for a Live TV play, below).
Set
`proxy.service.enabled: false` when only the Gateway reaches the proxy, so it
takes no LoadBalancer address of its own:

```yaml
plex:
  replicas: 3
httpRoute:
  enabled: true
proxy:
  enabled: true
  service:
    enabled: false
```

A request naming a Live TV session or a running transcode goes instead to
the pod whose Plex holds it, as "Live TV runs on one Plex pod" describes; the
recordings and guides still hold Live TV to one pod unless
`plex.liveTV.severalPods`. The plex.direct connection on the LoadBalancer
Service stays pinned by its `ClientIP` affinity as below, and does not pass
through the proxy.

### Sessions have to stay on one pod

`plex-main` (the chart's client Service, `<fullname>`) sets `sessionAffinity:
ClientIP` with `externalTrafficPolicy: Local`, and both halves are
load-bearing; the chart refuses to render any other policy, and the affinity's
three hours are `service.sessionAffinityTimeoutSeconds`. A playback session is many requests, and since
[ADR-0004](adr/0004-run-plex-on-every-pod.md) the transcode chunks are written to
a per-pod `emptyDir` — so a client spread across pods asks a pod for a chunk it
never produced, and playback stops with `Error code: s1001 (Network)` seconds
in. `Local` is what keeps the affinity meaningful: under the default `Cluster`
policy kube-proxy replaces the source address with a node's, so every external
client hashes the same and lands on one pod.

### A stopping pod lets its streams finish

A pod that is terminating has already left `plex-main`, so no new client
arrives there. The streams it holds are another matter: a session's transcode
chunks live only on that pod, so a client mid-stream cannot pick up where it
was on another one. The manager therefore drains before it stops Plex: it
waits, for up to `drain-timeout` (`CLUSTERPLEX_DRAIN_TIMEOUT`, default `2m`),
for the streams its proxy holds to finish on their own, and only then sends
Plex SIGTERM. A stream is a connection that moved at least 32 KiB towards
the client within the last fifteen seconds or so, counting bytes still
leaving the kernel's send queue. A client taking video or audio moves that
in a second; a web app polling its timeline every few seconds moves a few
hundred bytes, and its notification socket none for hours. Those two are
not streams and are closed with Plex rather than waited for -- while they
were waited for, every rollout took the full drain per pod and that client
stayed on a pod about to go, its next playback starting there. Restarting a
Plex that has stopped answering never drains.

The StatefulSet's `terminationGracePeriodSeconds` (180) has to cover the
drain plus the 30 seconds Plex gets to flush; shorter, and the kubelet kills
the pod mid-drain. A `PodDisruptionBudget` holds evictions to one pod at a
time for the same reason: each pod that goes takes its sessions with it.

What a drain cannot do is keep a client on the pod. A client that opens a new
connection after the pod started terminating lands elsewhere, and a transcode
it was watching starts again there from its position; a direct-play stream
carries on unchanged.

### What each pod reports

The manager serves Prometheus metrics on the probe port, `/metrics`:

| Series | Meaning |
| --- | --- |
| `clusterplex_plex_serving` | 1 while this pod's Plex answers for its library, 0 while it is withdrawn |
| `clusterplex_plex_sessions` | Items this pod's Plex is playing to clients, read from `/status/sessions` on every health check |
| `clusterplex_plex_transcode_sessions` | Of those, the ones it is transcoding |
| `clusterplex_proxy_connections` | Client connections open through this pod's proxy; what a drain waits on |
| `clusterplex_manager_is_leader` | 1 on the pod that holds the plex.tv lease; every pod serves regardless |
| `clusterplex_active_jobs`, `clusterplex_jobs_routed_total` | Helper processes running here, and intercepted helper invocations by binary and where they ran |
| `clusterplex_plex_log_lines_total{subsystem,level}`, `clusterplex_plex_log_bytes_total{file}`, `clusterplex_plex_log_files_deleted_total{file}` | Plex's own log lines read into the manager's records (see Logging), the bytes read per file, and the rotated or stale files deleted once read; `file` is the live name, never a rotated one |

Three pods splitting one library are invisible without these: nothing else
says which pod holds how many streams.

#### Tautulli's view

The same read of `/status/sessions` is taken apart the way Tautulli takes it
apart (`pkg/plex/activity`), so a dashboard can show what Tautulli would:

| Series | Meaning |
| --- | --- |
| `clusterplex_plex_streams{user,media_type,decision,location,player,platform,state,resolution}` | Playbacks being served. `decision` is Tautulli's: `transcode` when the video or audio is transcoded, `direct_stream` when either is copied into a new container, else `direct_play`. `media_type` is Plex's, or `live` for Live TV; `resolution` is the source's |
| `clusterplex_plex_stream_bandwidth_bytes_per_second{user,location}` | What Plex budgets for those playbacks, LAN and WAN |
| `clusterplex_plex_transcodes{video,audio,subtitle,hw_decode,hw_encode,transcode_node}` | Transcode sessions by decision, by hardware decoder and encoder (`none` is software), and by the node the transcode ran on. Plex reports every conversion as its own software transcode on its node; one the manager sent to the GPU pool takes the pool pod's node and the encoder and decoder its worker reported (`qsv`, `vaapi`) |
| `clusterplex_plex_transcodes_throttled` | Transcodes far enough ahead of their player that Plex throttled them |
| `clusterplex_plex_transcodes_lagging` | Transcodes slower than real time and not finished: a player waiting on them |
| `clusterplex_plex_plays_total{user,media_type,decision,player}` | Finished plays. A video play under two minutes is not counted (Tautulli's ignore interval); a track always is |
| `clusterplex_plex_plays_watched_total{user,media_type}` | Finished plays that got at least 85% through the item |
| `clusterplex_plex_watch_seconds_total{user,media_type}` | Time spent playing, paused time excluded |
| `clusterplex_plex_library_items{section,section_type,type}` | Items per library section: movies; shows, seasons and episodes; artists, albums and tracks. Counted every five minutes by the lease holder alone, so the series do not repeat per pod |
| `clusterplex_plex_server_info{version,platform}` | 1, labelled with this pod's Plex version |

Everything but the library is per pod, because each pod's Plex lists only
the sessions it serves: sum across pods for the cluster. A play starts when
a read first lists it and ends when one no longer does, so a play shorter
than the ten-second health check can go unseen, and a client a drain moves
to another pod starts a new play there. Watch time is credited per interval
by what the previous read saw, and at most 30 s per interval, so reads that
failed for a while are not counted as watching. A pod whose Plex has not
answered for 45 s reports no streams rather than the ones it last saw.

The `user` label carries Plex usernames, and `/metrics` is unauthenticated
on the probe port.

Plex sees a client's own address only when the proxy forwards a public one
("Client addresses" in `docs/media-proxy-pattern.md`): a client on a private
address arrives from `169.254.1.1`, the pod end of Plex's veth, and reads as
`lan`, which it is. A client that reports only timelines gets no `Session`
element from Plex, so its bandwidth reads 0.

#### OpenTelemetry

Titles are unbounded as Prometheus labels, so each finished play is also an
OpenTelemetry span, `plex.play`, from the read that first listed it to the
last one that did, each its own trace: `plex.title` (Tautulli's form, "Show -
S01E02 - Episode"), `plex.user`, `plex.player.*`, `plex.decision`,
`plex.transcode.*`, `plex.watch_seconds`, `plex.paused_seconds`,
`plex.progress_percent`, `plex.watched`, `client.address` and more. The
manager logs the same play as `play ended`.

Spans go nowhere unless an OTLP endpoint is configured, through the standard
environment the chart's `otel` values render:

| Value | Variable | |
| --- | --- | --- |
| `otel.endpoint` | `OTEL_EXPORTER_OTLP_ENDPOINT` | An OTLP/gRPC collector, e.g. `http://otel-collector.observability:4317`. Empty exports nothing. gRPC only: `OTEL_EXPORTER_OTLP_PROTOCOL` set to anything else is refused, logged, and leaves export off |
| `otel.insecure` | `OTEL_EXPORTER_OTLP_INSECURE` | Plain-text gRPC (default `true`) |
| `otel.resourceAttributes` | `OTEL_RESOURCE_ATTRIBUTES` | Extra resource attributes; `service.name` (`clusterplex-manager`), `k8s.pod.name` and `k8s.namespace.name` are set already |

With an endpoint, every series of `/metrics` -- these and the ones above --
is pushed as OTLP metrics too, through OpenTelemetry's Prometheus bridge,
every `OTEL_METRIC_EXPORT_INTERVAL` (default 60 s). The other standard
variables apply: `OTEL_TRACES_EXPORTER=none` or `OTEL_METRICS_EXPORTER=none`
turns one signal off, `OTEL_SDK_DISABLED=true` both, and the
`OTEL_EXPORTER_OTLP_TRACES_*` and `_METRICS_*` variants set one signal's
endpoint and options. The remote-execution spans the shim carries
(`ExecuteRemote`) export the same way.

#### Grafana

`charts/cluster-plex/dashboards/cluster-plex.json` is a Grafana dashboard of
the `clusterplex_*` series (`Cluster Plex`, uid `cluster-plex`). Set
`metrics.grafanaDashboard.enabled` and the chart ships it as a ConfigMap
labelled for Grafana's dashboard sidecar (`grafana_dashboard: "1"`, the
grafana chart's and kube-prometheus-stack's default; `labels`, `namespace`
and `annotations` beside it, e.g. `grafana_folder` for a folder). It picks
its Prometheus data source in a variable and filters by namespace and pod,
so it reads whatever scrapes the pods' probe ports. Its rows: an overview,
playback (now playing, streams by decision and location, bandwidth, plays and
watch time), transcoding (Plex's transcodes by hardware and node, helper
jobs, the GPU pool's conversions, refusals, startup overhead and encode
speed), libraries and clustarr's projection, the proxy and Live TV, and,
collapsed, each pod's resources. The GPU pool's and the remux pool's panels
fill only when their pods' probe ports are scraped too, not just the Plex
pods'. clustarr's chart ships its own (`Clustarr`, uid `clustarr`), and the
two link to each other through their shared tag, `media`.

### Measuring and sizing the manager

The manager is the pod's main process and, until the library is posted to
it (`plex.clustarr.source: push`), holds a copy of clustarr's library in its
heap. Three settings bear on what the pod holds:

- `plex.goGC` sets `GOGC`: how far the heap may grow past what is live
  before Go collects. Go's own 100 lets it reach twice the live heap; the
  chart's `50` holds it to one and a half. The manager allocates little
  once its log tailer has nothing to read (it took a 256 KiB buffer per
  log file every second until 2026-12-02), so the lower figure costs next
  to nothing. Empty sets none.
- `plex.goMemLimit` sets `GOMEMLIMIT`, which only bites as the heap nears
  it: a limit far above the heap changes nothing.
- `postgres.statementCache` (`--postgres-statement-cache`) is how many
  prepared statements the shim keeps on each connection
  (`PLEX_PG_STMT_CACHE_SIZE`; unset, the shim's own 128). This one sizes
  the database, not the pod: PostgreSQL holds each statement's plan in
  the connection's backend, 0.4 to 0.8 MB apiece for Plex's, and Plex's
  five or so busy connections held 56 to 107 MB each on talos. A smaller
  cache frees that and plans an evicted statement again when Plex next
  runs it; the shim's ten-minute counters line (`PLEX_PG_LOG_LEVEL=INFO`)
  says how often that happens.
- `--pprof` (`CLUSTERPLEX_PPROF`, chart `plex.pprof`) serves Go's profiles
  under `/debug/pprof/` on the probe port: `heap`, `allocs`,
  `profile?seconds=30`, `goroutine`. Off unless asked, the probe port being
  open to the pod network. Through the API server:
  `kubectl get --raw /api/v1/namespaces/<ns>/pods/<pod>:8080/proxy/debug/pprof/heap > heap.pb.gz`,
  then `go tool pprof -sample_index=inuse_space heap.pb.gz`.

### Settings that are per-pod, not per-cluster

Rate limits apply to one Plex process, and every pod runs one. `WanTotalMaxUploadRate`
set to 2000000 across three replicas lets the cluster serve three times that.
Divide by the replica count to get the cap that was intended.

`DatabaseCacheSize` sizes SQLite's page cache. The library is PostgreSQL now, so
it reaches only the per-pod shadow database the shim rebuilds on every start;
tune PostgreSQL instead.

The local admin token is per process, and its file is not. Plex writes a fresh
`.LocalAdminToken` on every start into its state directory, which is on the
shared claim, so with three pods starting together the file holds whichever
Plex started last and the other two refuse it with 401. The manager therefore
authenticates with the server's own `PlexOnlineToken` from `Preferences.xml`,
one value for every pod, and falls back to the local admin token only on a
server that has not been claimed. Anything else that calls a pod's API with
the file's token should expect to be refused by two pods in three.

Note that GDM discovery (UDP 32410-32414) does not cross the link either.
Broadcast discovery already did not work across pod networking, so nothing that
worked before stops working.

### Running without privilege

The pods run privileged by default. Plex's network namespace needs
`CAP_SYS_ADMIN` to create and `CAP_NET_ADMIN` to wire up, and IPv4 forwarding
on in the pod namespace; privilege gives all three, and the render device for
hardware transcoding with it.

The form without privilege is `k8s/components/unprivileged` (chart:
`plex.unprivileged: true`): the two capabilities, and the forwarding set by
Kubernetes through the pod's `securityContext.sysctls` before any container
starts, which the manager then finds already on. The cluster has to provide
two things first:

- `net.ipv4.ip_forward` is an "unsafe" sysctl to Kubernetes, so every kubelet
  must allow-list it (`KubeletConfiguration` `allowedUnsafeSysctls`), or the
  pod is rejected with `SysctlForbidden`. `hack/kind.sh` creates kind
  clusters with it allowed.
- The render device has to come from a device plugin, for example
  `gpu.intel.com/i915` in the container's resources. Mounting `/dev/dri` is
  not enough: Plex finds the device and the device cgroup refuses it, and it
  transcodes in software. Everything else works unprivileged, tried on kind.

### Changing the link subnet

`--plex-subnet` sets the point-to-point link joining the pod to Plex's
namespace, and defaults to `169.254.1.0/30`. Nothing outside the pod ever sees
it, so the only reason to change it is a collision with a route the pod already
has:

```yaml
plex-subnet: 10.255.0.0/30
```

It must be IPv4 and hold at least two addresses, so `/30` or wider. The first
usable address is the pod side, the second is Plex.

## The library database, declared to CloudNativePG

The manager prepares its own database by default: on every start it creates
the schema and the extensions if they are missing, loads the schema files
into a schema that holds no table, and replaces the compatibility functions.
That needs nothing but a database and a role that owns it.

`postgres.cnpg.enabled` (`--postgres-cnpg`, `CLUSTERPLEX_POSTGRES_CNPG`) is
for a database that [CloudNativePG](https://cloudnative-pg.io) keeps, where
those are resources: a `Cluster` that makes the database, and a `Database`
that states its schemas and extensions. cluster-plex makes neither resource
and touches none. Under clustarr's chart, clustarr's manager declares both
(`cluster-plex.postgres.cnpg.enabled` there, the same key seen from the
parent), and there is nothing more to set. With the switch on:

- **The manager creates no schema and no extension.** It waits, a minute at
  most, for the ones the `Database` states: `postgres.schema` with `pg_trgm`
  and `unaccent`, `plex_fuzzy` with `fuzzystrmatch`, and `clusterplex`. If
  they do not come it stops and names what is missing; it never makes one
  for itself, since two declarations of one schema is how an owner or an
  extension's schema gets changed under a running Plex.
- **The chart renders the schema as init SQL**: the ConfigMap
  `<fullname>-postgres-init-sql`, six files that are exactly what the
  manager's first start sends an empty database (`make postgres-init-sql`
  writes them from `hack/plex-postgresql/schema`; a test holds them to it).
  A `Cluster` that names them in
  `bootstrap.initdb.postInitApplicationSQLRefs` creates the database with
  Plex's tables in it, and the first pod's start sends it no schema file at
  all. Only for `postgres.schema: plex`, the schema the files name.
- **A database that came without its tables is loaded by the first pod**, as
  it always was. The operator runs init SQL once, when it creates a
  database: a `Cluster` that is already there never runs it, and neither
  does a `Database` added to one.

How a start tells the two apart: the last file writes the revision of the
others, a hash, as the schema's comment
(`SELECT obj_description('plex'::regnamespace)` shows
`clusterplex/schema-revision=<hash>`). A start under the switch that finds
its own image's revision there does nothing; one that finds another, or
none, prepares the schema as every start did and writes its own. So an
image newer than the chart that rendered the ConfigMap costs one ordinary
start, not a broken one.

For an install of this chart alone, these are the two resources, for a
release named `plex`:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: plex-db
spec:
  instances: 2
  storage:
    size: 20Gi
  bootstrap:
    initdb:
      database: plex
      owner: plex
      postInitApplicationSQLRefs:
        configMapRefs:
          - {name: plex-postgres-init-sql, key: 00-prepare.sql}
          - {name: plex-postgres-init-sql, key: 10-plex_schema.sql}
          - {name: plex-postgres-init-sql, key: 20-seed_data.sql}
          - {name: plex-postgres-init-sql, key: 30-sqlite_column_types.sql}
          - {name: plex-postgres-init-sql, key: 40-pg_compat_functions.sql}
          - {name: plex-postgres-init-sql, key: 90-revision.sql}
---
apiVersion: postgresql.cnpg.io/v1
kind: Database
metadata:
  name: plex-db-plex
spec:
  name: plex
  owner: plex
  cluster:
    name: plex-db
  schemas:
    - {name: plex, owner: plex, ensure: present}
    - {name: plex_fuzzy, owner: plex, ensure: present}
    - {name: clusterplex, owner: plex, ensure: present}
  extensions:
    - {name: pg_trgm, schema: plex, ensure: present}
    - {name: unaccent, schema: plex, ensure: present}
    - {name: fuzzystrmatch, schema: plex_fuzzy, ensure: present}
```

and the chart's values point at what the operator makes of them:

```yaml
postgres:
  host: plex-db-rw
  passwordSecret:
    name: plex-db-app
    key: password
  cnpg:
    enabled: true
```

The files run in the order the `Cluster` lists them, each as one batch, as
the superuser. Each makes itself the database's owner first, so every table
is the role's that Plex connects as, and passes over a statement that fails
with a warning in the operator's log, as the manager's own load does: the
schema file has two that always fail, harmlessly, and a batch that stopped
at them would leave no database. Each leaves the session's role, search path
and settings as it found them, for whatever script the `Cluster` lists next.

What stays in the manager with the switch on: the tables in `clusterplex`
(guide builds, the cloud guide's cache and budget) and the Live TV guides'
staging schemas are made where they are first used, and Plex runs its own
migrations in its own schema.

### A rotated password

The role's password reaches a Plex pod twice: as `CLUSTERPLEX_POSTGRES_PASSWORD`,
a variable read when the manager starts, and as a file, the same Secret key
mounted at `/var/run/secrets/clusterplex/postgres/password`
(`--postgres-password-file`, `CLUSTERPLEX_POSTGRES_PASSWORD_FILE`). The
kubelet rewrites the file when the Secret changes; nothing rewrites a
variable. So everything in the pod that opens a connection reads the file as
it opens one:

- **The manager** reads it for each connection of its pool and for each
  connection it opens by itself (the schema's start, a guide build).
- **Plex** reads it through the shim, which the supervisor hands the path as
  `PLEX_PG_PASSWORD_FILE` (plex-postgresql v1.3.17-clusterplex.64 and later;
  an older shim ignores the variable and keeps the password it started
  with). A PostgreSQL session is asked for its password once, so the
  sessions Plex holds stay as they are, and each one it opens later, after
  the idle parker closed it or the server went away, takes the file's
  password. Plex is not restarted for it, and no stream is cut unless the
  file comes late to a pod that is opening connections (below).

The variable stands while the file is absent or empty, which is the whole
story for a Secret nobody rotates.

**The order, and what it costs.** With CloudNativePG the server takes the
new password within seconds of the Secret changing (1 s to 5 s measured),
and the kubelet rewrites the file at its next sync of the pod, up to a
minute and a half later (between 9 s and 90 s after the Secret in seven
measurements on kind). A connection opened in between is refused; the
sessions already open are not touched. What that costs a pod is how many
connections its Plex opens in that time, and it opens one whenever a thread
finds none free (the shim's pool grows on demand) or wakes one the idle
parker closed. Seen on a kind pod of this chart, the published image
(2026-12-30):

- **A quiet pod notices nothing.** Ten rotations with the file up to 69 s
  behind: at most one connection refused, no health check missed, the same
  Plex process throughout. Followed to its end, with the role's sessions
  ended after the file changed, 60 of 60 requests were answered on a
  password only the file held.
- **A pod opening connections fails those requests.** Four minutes after
  its start, 84 were refused in a 6 s wait and one health check was missed.
  With every session ended in the second the password changed (what a
  failover of the database at that moment does), 159 were refused in 9 s,
  the first request failed and one health check was missed. Plex was not
  restarted in either.
- **Past 30 s of that, Plex is restarted in place**, as for any other outage
  of the database: three health checks missed in a row. With the file held
  back 40 s and every session ended, Plex was restarted at 32 s, was refused
  as well, and answered 3 s after the file changed, in the same container.
- **Past 90 s the container restarts.** With the file held back longer, Plex
  was restarted at 34 s and 59 s, the manager gave the pod up at 89 s
  ("Plex keeps dying") and the new container, which reads the Secret afresh,
  was ready 140 s after the password changed.

So a rotation never locks a pod out for good, and costs a pod its streams
only when its file comes late while it has to open connections. Nothing
reads the old password again afterwards.

The wait is the kubelet's, and a change to the pod's annotations ends it:
it syncs the pod at once and rewrites the file (0.4 s to 0.8 s after the
Secret in four trials, against 46 s and 69 s without). Whoever rotates by
hand can do that for every Plex pod in the same step:

```sh
kubectl -n <namespace> annotate pod -l <the Plex pods' labels> \
  --overwrite password-rotated="$(date +%s)"
```

**What does not follow.** The proxy and the transcode pools hold no
database password. The library connection of a pod that reads clustarr's
store directly (`plex.clustarr.library.secretName`, only while the library is not
posted) is opened from a variable and needs a restart.

## Provisioning libraries and following clustarr

The manager can set up Plex's metadata agents and libraries itself, so that
nothing is configured in the Plex UI, and keep a library current with a
[clustarr](https://github.com/mediactl/clustarr) install. Three keys under
`plex:` declare it (chart values of the same names):

```yaml
plex:
  metadataProviders:
    - uri: http://clustarr-ui.clustarr-system.svc:8080/plex/movies
    - uri: http://clustarr-ui.clustarr-system.svc:8080/plex/tv
  libraries:
    - name: Movies
      type: movie            # movie | show (artist: native only)
      provider: tv.plex.agents.custom.clustarr.movies
      language: en-US
      locations: [/media/movies]
      switchAgent: false
      formerNames: [Clustarr Movies]   # titles the library had before
      preferences:            # the library's own settings, by Plex's id
        - {name: enableCinemaTrailers, value: "0"}
    - name: Music
      type: artist
      provider: tv.plex.agents.nfo.music   # a built-in agent
      locations: [/media/music]
      native: true            # Plex scans and matches it; nothing projected
  clustarr:
    enabled: true
    namespace: clustarr-system
    pathMappings:
      - {clustarr: /data/media, plex: /media}
```

- **The library is read from clustarr or posted, never both**
  (`plex.clustarr.source`). `watch`, the default, reads clustarr's Movies,
  Series, Episodes and MediaFiles. `push` reads none of them: whoever owns
  the files posts them to the manager's port (8080, the `<name>-workers`
  Service), with a Plex token in `X-Plex-Token`:
  `PUT /api/v1/library/files/{id}` (one file: its path, its tracks, the
  items it is on), `DELETE /api/v1/library/files/{id}`,
  `PUT /api/v1/library/items` (ratings, and "what the provider answers
  changed") and `POST /api/v1/library/sync` (the owner's whole library by id
  and version, answered with what to post). Nothing is kept but Plex's own
  rows. The documents are in
  `docs/superpowers/specs/2026-12-02-pushed-library-design.md`.
- **Only the Lease holder acts,** so Plex's configuration has one writer at a
  time. It provisions when it wins the Lease and every 10 minutes after,
  backing off from 30 seconds while Plex or a provider is not answering yet.
- **It creates and updates; it never deletes.** A provider is registered by
  its root, one agent is created per provider (clustarr's alone, no Plex
  fallback), and each library is created on its provider's agent. Removing an
  entry leaves it in Plex. Live TV is the one exception, below.
- **An existing library on another agent is only reported** unless
  `switchAgent: true`: `clusterplex_library_agent_drift{library}` reads 1 and
  the manager logs it. With `switchAgent` set, the library is moved onto the
  agent and force-refreshed, since Plex otherwise applies a new agent only to
  items added afterwards.
- **A native library is Plex's own** (`native: true`). PMS takes a custom
  metadata provider for movie and show libraries only: it refuses one for a
  music library's artist, album and track types. So a music library (type
  `artist`) is declared native on one of Plex's built-in agents --
  `tv.plex.agents.nfo.music`, which reads the `artist.nfo` and `album.nfo`
  files clustarr writes beside the files, MusicBrainz ids included -- and
  the section is created as Plex Web creates one (type 8, scanner Plex
  Music, the agent's own group; no provider registered, no group created).
  cluster-plex owns nothing in it: the projection writes no row there, the
  seeder seeds no file, the scan route leaves its scans to Plex, and its
  analysis settings are left as Plex has them. `name`, `formerNames`,
  `switchAgent` and `preferences` work as for any library. A library that
  is not native is a movie or show library on a custom provider. Plex's
  own `tv.plex.agents.music`, on every PMS, takes an artist by the
  MusicBrainz id in its artist.nfo and the art beside the files, but shows
  Plex's text; the NFO agent shows clustarr's, and is listed only on a
  claimed server (PMS 1.43.5.11079, 2026-12-03). An audiobook library wants
  `enableTrackOffsets` and `respectTags` on (each part's progress kept, the
  titles from the tags). Nothing asks Plex to scan a native section but the
  nightly refresh CronJob.
- **A library is renamed in place through `formerNames`.** A library is
  found by its `name`, so changing only the name would create a second,
  empty library beside the old one. List the old title under `formerNames`
  and the lease holder renames the section instead: when no section is
  titled `name` and exactly one section of the library's `type` is titled
  one of the former names, it sends Plex Web's own edit (`PUT
  /library/sections/<key>` with `name` and the section's agent, scanner,
  language and every location again) and creates nothing. The section keeps
  its key, items, collections and hubs. Two sections under former names, or
  a section titled `name` beside one under a former name, is a conflict: it
  is logged, `clusterplex_library_agent_drift{library}` reads 1, and
  neither section is renamed, created beside, moved to another agent or has
  its settings written until a person renames or deletes one in Plex
  (clustarr's rows are not projected into that library meanwhile). A former
  name may not be another library's name or former name. Keep the entry
  after the rename: a PlexCollection's `spec.library` never changes, and it
  and a PlexHubLayout go on finding the library by a former title.
- **Each library's own settings are held too**, on every pass. A show library
  defaults to `useSeasonTitles` on, since Plex ships it off and then drops
  the season names clustarr's provider sends ("Book 1: Water"); an item takes
  its names at its next refresh. `preferences` (by Plex's id, a list, since
  the ids are case sensitive) overrides a default or sets any other setting
  the library has; one it does not have is logged and skipped. The analysis
  switches above are fixed and refused there.
- **Following clustarr** watches its MediaFiles, Movies, Series and Episodes
  read-only (the chart grants `get`, `list` and `watch` in
  `plex.clustarr.namespace`, plus the token Secret below when one is named). A file that appears, moves or
  goes away rescans its folder, 30 seconds after the folder goes quiet; more
  than 50 folders at once rescan the library instead. An item whose metadata
  changes is refreshed, a minute after it goes quiet. The refreshes are
  paced: `plex.clustarr.refreshAtOnce` (1) are sent at a time, a newly
  added item's first and then the longest waiting, and the next only once
  Plex has finished its "Updating Metadata" (or after ten minutes of it).
  A change that touches every title -- clustarr rewriting its artwork --
  would otherwise fill Plex's own queue, which works three items at once
  (talos, 2026-11-16: 1.4 of a Raspberry Pi's four cores for an hour). A
  negative value sends every refresh as it falls due. `pathMappings`
  translate clustarr's paths to Plex's, longest prefix first.
- **Plex has to see clustarr's files.** Set `storage.media.existingClaim`
  (and `subPath` if needed) to a claim **in Plex's namespace** bound to the
  same volume as clustarr's library; the chart then mounts it at `/media`
  instead of creating `<release>-media`. A claim is namespaced, so
  clustarr's own claim in its namespace cannot be named here: create a
  second claim (for NFS, a second PersistentVolume for the same export, or
  one the storage class lets two namespaces share).
- Watch `clusterplex_clustarr_watch_synced`: it reads 0 when the watch has
  not synced within two minutes, which is what missing clustarr CRDs, a
  wrong `plex.clustarr.namespace` or missing RBAC look like.
- **Plex's rows for the provisioned libraries come from clustarr** (ADR
  0008). The lease holder writes each MediaFile's item, folder, part,
  media row, streams and markers straight into the library the moment
  clustarr records it, and updates the same row when a file is renamed
  or transcoded, so Plex shows one version and nothing lands in the
  trash. Plex's scanner never runs for those libraries. "Scan Library
  Files" is a reconcile of Plex's rows against clustarr's records: it
  takes seconds, adds what is missing, removes what clustarr no longer
  has, and leaves alone any file clustarr never imported. The chart
  points the proxy's `scan-route` at the manager's `/api/v1/scan`; a
  client that reaches Plex over TLS still gets Plex's own walk, which
  finds nothing to do. `pathMappings` must cover every clustarr root
  folder, or its files are counted as unmappable and never projected.

### Declared by clustarr instead of by values

clustarr can declare the server's settings, metadata providers and libraries
itself (its PlexServer and PlexLibrary resources, clustarr ADR-0032). Its
manager puts the whole declaration to the manager's port, `PUT /api/v1/config`
with a Plex token in `X-Plex-Token`, as it posts the library:

- **A declaration replaces `plex.preferences`, `plex.metadataProviders` and
  `plex.libraries` wholesale**, never key by key. The values apply again only
  when clustarr releases the server (`"release": true`, sent when its
  PlexServer is deleted). The manager logs at start which values keys a stored
  declaration supersedes; delete them from the values once clustarr declares.
- **It is kept on the config volume** (`cluster-plex/declaration.json` under
  Plex's config directory), replaced whole, so every pod reads the same one and
  it survives the lease holder's restart. A pod that does not hold the Lease
  forwards the request to the one that does; the answer comes from it.
- **Folders are clustarr's paths**, mapped by `plex.clustarr.pathMappings`. A
  folder no mapping covers refuses the whole declaration (422); anything else
  that would not apply -- a preference cluster-plex forces, a library declared
  twice, a provider that is no URL -- refuses it whole too (400), and nothing
  is changed.
- **Applying is one provisioning pass, answered**: each provider registered or
  refused (Plex refuses a provider for types it cannot take; only that
  provider's libraries wait, the rest are applied), each library's section,
  agent, folders and drift, and the sections no library declares (reported,
  never deleted). The same declaration again answers from the last pass
  without asking Plex. `?dryRun=true` answers the plan -- what a pass would
  create, rename, move or set -- and changes nothing.
- **Its preferences are every pod's.** Each pod re-reads the declaration every
  10 seconds and sets on its own PMS (`PUT /:/prefs`) any declared preference
  that differs; one a later declaration no longer names is returned to Plex's
  default on every pod.

### Collections and hubs

With `plex.clustarr.enabled` the lease holder also reconciles two of
clustarr's resources in `plex.clustarr.namespace` into its Plex, under the
field manager `cluster-plex`; the chart grants what each needs there, and
an image newer than its chart's RBAC, or a clustarr without the CRD, waits
and logs once.

- **PlexCollection** is one Plex collection: a smart filter, a list of
  members or a TMDB collection, and its presentation. cluster-plex writes
  its status and its finalizer (clustarr's
  `docs/superpowers/specs/2026-11-10-plex-collections-design.md`).
- **PlexHubLayout** is one library's hubs, Plex Web's "Manage
  Recommendations": `spec.hubs` lists hubs in the wanted order -- a
  built-in one by its Plex `identifier` (`movie.recentlyreleased`), a
  `collection` by the PlexCollection's name, or a `collectionTitle` no
  resource manages -- each with `libraryRecommended`, `home` and
  `friendsHome`. The listed hubs are put first, in that order, and
  promoted where each says; hubs the layout does not list keep Plex's
  order after them and their visibility. A collection's hub that does not
  exist is made. An entry removed from the layout is left as Plex has it,
  and deleting the layout changes nothing in Plex. The annotation
  `catalog.clustarr.io/hubs-reset` (any new value; an RFC 3339 time by
  convention) is Plex Web's "Reset Customization", done once per value and
  recorded in `status.resetHandled`; the layout is applied again on top.
  `status.hubs` is Plex's own list, in Plex's order (at most 200), and
  `Ready` says whether every entry was applied (`Synced`), or names what
  was skipped: `LibraryNotFound`, `CollectionNotReady` (the PlexCollection
  holds no Plex collection yet), `CollectionNotFound`,
  `CollectionAmbiguous`, `UnknownIdentifier`, `InvalidEntry`, `Conflict` (an
  older layout of the same library) or `PlexUnavailable`. An entry that
  cannot be resolved is skipped; the others are still applied. cluster-plex
  writes the status alone, and takes no finalizer.
- **A collection a layout lists takes its visibility from the layout**: the
  PlexCollection's own `spec.visibility` is not applied while a
  PlexHubLayout of the namespace lists it by name, and applies again within
  ten minutes of the layout no longer listing it.
- A layout is synced when it is added, when its spec or its reset
  annotation changes, when a PlexCollection gains, loses or changes its
  Plex collection, every ten minutes and after Plex restarts; never while
  this pod's Plex is not serving. An idle pass is one `GET
  /hubs/sections/<key>/manage` (and one listing of the library's
  collections when the layout has a `collectionTitle` entry) and no write,
  to Plex or to the status. Only a claimed server lists hubs to manage; an
  unclaimed one reads `PlexUnavailable`.
- The design, the exact requests and what is not yet proven against a
  server are in
  `docs/superpowers/specs/2026-11-16-plex-hub-layout-design.md`.

| Metric | Meaning |
| --- | --- |
| `clusterplex_provision_runs_total{result}` | Provisioning passes: `converged`, `pending` or `error` |
| `clusterplex_library_agent_drift{library}` | 1 while a configured library is on another agent |
| `clusterplex_clustarr_scans_total{scope}` | Rescans sent, `folder` or `section` |
| `clusterplex_clustarr_refreshes_total` | Item refreshes sent |
| `clusterplex_clustarr_unmappable_paths_total` | clustarr paths no mapping covers |
| `clusterplex_clustarr_uncovered_paths_total` | Mapped paths no library covers |
| `clusterplex_clustarr_watch_synced` | 1 once the clustarr watch has synced |
| `clusterplex_seed_files_total{result}` | Files projected: `seeded`, `unmatched` (the item is not in clustarr's caches yet) or `error` |

### The posters clients ask for

clustarr draws a second, compact rendition of a poster, its rating badges
and title image larger, for a client that shows the poster small (clustarr's
design of 2026-11-27). A client asks Plex's photo transcoder for a poster at
a size (`GET /photo/:/transcode?width=..&height=..&url=/library/metadata/<id>/thumb/<ts>`),
and the manager's proxy, which is on that request's way, is where a small
one is answered:

```yaml
plex:
  compactPosters:
    mode: observe     # off (default) | observe | serve
    rules:
      - maxWidth: 450 # a request is small when its box is no wider, in pixels
```

In `observe` every request goes on to Plex exactly as before. The proxy
counts each in `clusterplex_poster_requests_total{platform,width,request}`:

- `platform` is the client's `X-Plex-Platform` when it is one of a fixed
  list, `other` when not, `none` when it sent none;
- `width` is the upper bound of the bucket the width asked for falls in
  (100, 150, 200, 250, 300, 400, 450, 500, 600, 800, 1000, `+Inf`; `none`);
- `request` is what it would have met: `paired` (the row shows a poster
  Plex downloaded and clustarr lists a compact twin for it, read from
  `<plex.clustarr.uiURL>/plex/compact-posters` once a minute), `unpaired`
  (a downloaded poster with no twin), `cloud` (the row is stuck on its
  match result's thumb, which Plex's cloud photo service serves),
  `other` (a poster the user picked, or no such row), `unread` (the row
  could not be read), `dropped` (more requests at once than the observer
  looks at), and `not-poster-local`, `not-poster-plex-cloud`,
  `not-poster-public`, `not-poster-none` for a request for any other image,
  by where that image is.

It also logs one line per distinct kind of request (subsystem `posters`):
platform, product, the size asked, whether the platform and the token
travelled in a header or the query, whether the proxy ended the request's
TLS, and the names of the query's parameters. Never a token, a title or an
item's key. The setting is read at the manager's start. Only requests the
proxy reads are seen: plain HTTP, and TLS the proxy ends with Plex's own
certificate.

In `serve` a request is answered by the proxy when all of this holds, and
left to Plex otherwise (declining is always safe):

1. it asks for an item's poster (`/library/metadata/<id>/thumb/<ts>`), as a
   JPEG or with no `format`, with only the parameters `width`, `height`,
   `minSize`, `upscale`, `format`, `url` and `X-Plex-*`;
2. its box is no wider than a rule's `maxWidth`. A rule is a size and
   nothing else: an image request names no platform (Plex for iOS sends a
   User-Agent and its token; it asks for every poster in a 360 x 360 box);
3. the row shows a poster Plex downloaded, and clustarr's pairing list
   (`<plex.clustarr.uiURL>/plex/compact-posters`, read once a minute) names
   a compact twin for exactly that poster;
4. Plex would show this client the item: Plex is asked for the item with
   the client's own token, once per token and library for ten minutes (a
   refusal is kept one minute);
5. the twin can be fetched from clustarr's `/art` and scaled within 5 s.
   Four are made at a time; the scaled answers are kept, 64 MiB of them.

The answer is the compact poster scaled as Plex scales the regular one
(`minSize=1` covers the box, anything else fits inside it, never larger
than the poster), with Plex's own headers: `200`, `image/jpeg`,
`Cache-Control: max-age=259200`, no validator. A client therefore keeps a
poster it already has for up to three days: switching `serve` on changes
what a client shows as its cache turns over, or at once when its image
cache is cleared.

`clusterplex_poster_answers_total{result}` counts what `serve` did:
`served`, or why the request was left to Plex: `not-poster`, `params`,
`format`, `size`, `large`, `row` (the row shows a picked or uploaded
poster, or is not there), `unpaired` (no compact twin), `no-token`,
`denied`, `bytes` (clustarr did not give the twin, or the box asks more
than the twin has), `time`, `panic` (the server failed; logged). `serve`
needs `plex.clustarr.uiURL` and at least one rule; without either it
observes and says so at start. After three failures in a row clustarr is
taken to be down and requests are left to Plex at once for 30 s.

### The cloud catalogue in a search

A Plex app asks three places when its user searches: the server's library,
the server's Live TV guide, and Plex's cloud catalogue ("More Ways to
Watch"), which is where a title the library lacks is found and put on a
Watchlist. The app asks the third only when Plex's own
`discover.provider.plex.tv/settings/searchProviders` lists `discover` for
the account, and Plex lists it for no managed account of a Plex Home. That
answer is Plex's host's and passes no proxy of ours; the server's own
search answer does.

```yaml
plex:
  discoverSearch:
    mode: add         # off (default) | observe | add
    accounts: managed # managed (default) | everyone
```

In `observe` every search goes on to Plex exactly as before, and the proxy
counts it in `clusterplex_search_requests_total{platform,route,result}`:
`platform` as for the posters, `route` is `library` (`/library/search`) or
`hubs` (the older `/hubs/search`), `result` is `observed`. It is how to
learn which apps ask which search before switching `add` on.

In `add` the proxy answers a search itself when all of this holds, and
leaves it to Plex otherwise:

1. it is a `GET /library/search` asked in JSON, with words, for `movies` or
   `tv` among its `searchTypes`, and not a page of an answer;
2. its account is one of `accounts`. `managed` is the managed accounts of
   the owner's Plex Home alone: the owner's app and a friend's ask the
   cloud themselves, and merge a title the server also answered with the
   cloud's own, so a friend would gain nothing (Plex Web, 2026-12-30: the
   same results with and without). `everyone` is every account plex.tv
   lists for the server but the owner's.

Whose a search is is told by the token it carries. A client never sends
the server its account's own token: each of the owner's devices sends one
of its own, and every other account the one plex.tv made for it and this
server. plex.tv lists them to the owner
(`GET /api/v2/server/access_tokens`), each that is not the owner's with its
account, and the Home's members (`GET /api/v2/home/users`) say which
accounts are managed and under which profile. Every pod reads the two
through its manager's plex.tv relay, so plex.tv is asked by the lease
holder alone, at start, every 15 minutes, and within a minute of a token
the lists do not name. An account that is not known gains nothing, under
either value: what it may be shown is not known either. A token is kept as
its SHA-256.

**An account is shown of the cloud what its share lets it be shown of the
library** (owner, 2026-12-30: "We should filter the results based on the
content rating settings for a managed user"). The token list holds each
share's filters (`settings.filterAll`, `filterMovies`, `filterTelevision`),
and plex.tv writes a restriction profile there as the content ratings it
allows: the Younger Kid profile reads `contentRating=G,TV-G,TV-Y,...` with
those ratings' equivalents abroad, for films and for shows. The cloud's
search does not say a title's rating; its page of one title does
(`GET /library/metadata/{id}` with no token and no parameter). The cloud
gives that page to anyone for the titles it has a public page of, the
better known ones, and answers 401 for the rest: 75 of 95 titles over ten
searches were given on 2026-12-30. So for an account whose share names
ratings, the proxy reads the rating of each of the cloud's titles there,
all at once and within the same 2 s, and keeps it a day (an hour for a
title with none, or one the cloud would not give). It then adds a title
only when the share's filter for its kind allows it, by the rule Plex holds
the library's own titles to:

- under a list of allowed ratings (`contentRating=`), a title with another
  rating, or with none, is not added (on the owner's server Plex showed the
  Younger Kid account 75 of 1470 films: exactly those rated on its list);
- ratings left out (`contentRating!=`) hide the titles that carry one of
  them, and no other;
- a share that shows only what carries a label (`label=`) gains no title of
  that kind: no title outside the library has a label. Labels left out
  (`label!=`) limit nothing here;
- a rating that was not given is not a title with none: the title is not
  added, whichever way the share names ratings. One the cloud keeps for an
  account is asked about again after an hour, and one it failed to answer
  for at the next search. No token is sent to get one: the proxy holds only
  the caller's and the server's own, and neither is the cloud's to see for
  a search.

`clusterplex_search_titles_withheld_total{reason}` counts the titles the
library lacks that were not added for it: `rating`, `unrated`, `unread`
(the rating was not given), `label`.

The proxy asks Plex the search as it came and, at the same time, the cloud
the same words (`limit=10`, within 2 s, kept one minute per words, types
and language; it answers in a tenth of a second or three). Of the cloud's titles it drops those Plex's answer lists and
those the caller's library holds (Plex is asked `/library/all?guid=...`
with the caller's own token, so what is held is what the caller may see),
and adds the rest after Plex's own results. How a title is written depends
on the app, which is told by whether its search asks for media that is not
the library's (`includeExternalMedia=1`):

- **An app that asks (Plex Web)** draws a row by its `source`. It is given
  each title exactly as the cloud wrote it; the `source` names the Discover
  provider, which every account's app has, so the app opens Plex's own page
  for it, Add to Watchlist and all.
- **Plex for iOS** does not ask, and takes every row of the server's answer
  for one of the server's. It is given each title with no `source` and
  otherwise as the cloud wrote it, and opens it by asking this server for
  the title's page, which the proxy answers ("Plex for iOS" below).
- **Any other app that does not ask** is left to Plex (`library_only`):
  what it makes of such a row is not known.

Any doubt leaves the answer as Plex wrote it: the cloud slow or down, or Plex not saying which
titles it holds. A search waits for the cloud, so after three failures in
a row the cloud is taken to be down and searches are answered at once
without it for 30 s. Why it failed is logged at debug (subsystem `search`),
never with the address asked.

Nothing of the caller goes to the cloud but the words searched for and the
`X-Plex-Language` asked in: no token, no client identifier, no address but
the pod's. So every pod asks it, lease or no lease; with `block-plex-tv`
set it is not asked at all and `add` observes, saying so at start. No log
line and no metric holds the words, a title or a token.

`result` says what became of a search in `add`: `added`, `none` (the cloud
had no title the library lacks that the account may be shown), `owner`,
`not_managed` (a friend), `unknown` (plex.tv's lists do not name the token,
or have not been read), `not_titles` (no words, or neither movies nor
shows asked for), `paged`, `not_json` (asked in XML, which the cloud does
not write its titles in), `library_only` (the search asks for no media
that is not the library's, and its app is not one seen to draw a cloud
title as a row of the server's own), `plex_failed` (the request went on to Plex
untouched), `cloud_failed`, `check_failed`, `guide` and `guide_none`, and
`trial` (both below).
`clusterplex_search_titles_added_total` counts the titles added. Only
searches the proxy reads are seen: plain HTTP, and TLS the proxy ends with
Plex's own certificate.

With `add`, a search of the library by Plex for iOS also gains the rows
of the server's Live TV guide. Plex answers a search of its guide on the
guide's own path (the provider's `universalsearch` feature,
`/tv.plex.providers.epg.xmltv:<id>/library/search`) and nothing of it on
`/library/search`, even for a search that names `livetv` among its types
(asked of Plex on 2026-12-30 as the owner and as a managed member: no row
on the library's path, 3, 3 and 31 on the guide's). Plex Web asks both
paths; Plex for iOS (2026.24.1) asks the library alone, with `livetv`
among its types, and in six weeks of its own log never the guide's, so no
search in that app found anything of the server's Live TV, the owner's
included. For a search that names `livetv`, asked in JSON and not paged
by an app whose `X-Plex-Platform` is `iOS` (the one app seen to ask so; a
list in `pkg/plex/search/guide.go`), the proxy asks Plex which guides the
caller has (`/media/providers`) and each guide the same words
(`searchTypes=livetv`), both as the caller, while Plex answers the search
itself, and adds the guide's rows after the answer's own (and after the
cloud's titles, for a search that gains those), each as Plex wrote it.
Whoever asks gains them, the owner too: Plex answers the guide as the
caller, so a caller is shown of it what Plex shows them. The guides have
4 s together (one answers in one to two and a half seconds, about as long
as the library does); none, a refusal or an answer that does not read
leaves the answer as Plex wrote it. `result` is then `guide` (rows were
added and the search is not one that gains the cloud's titles) or
`guide_none`; `clusterplex_search_guide_rows_added_total` counts the rows.
At debug (`logging.subsystems.search: debug`) the pod logs, for each
search asked of the guides, whose it was (`owner`, `managed`,
`not_managed` or `unknown`), how many letters it had and how many rows the
guides gave, and says when Plex lists the caller no guide: which of an
app's searches gained nothing, and whose, without the words.
It has no setting of its own: `observe` or `off` ends it with the cloud's
titles, with no restart.

#### Plex for iOS: the titles as rows of the server's own

This is settled, built in and needs no setting beyond `mode: add` (owner,
2026-12-30, after a managed member's search, tap and Watchlist press on a
phone: "this looks perfect ... Lock this in"). It is three things, and each
was found on the owner's phone with Plex for iOS 2026.24.1 (build 2364):

1. **The row has no `source`.** The app takes every row of
   `/library/search` for an item of the server's. A row that names the
   Discover provider as its `source` made it throw its whole screen away a
   third of a second after the answer came (its own log: after each of the
   eight answers the proxy wrote for a managed member, never after one
   Plex wrote). The same row with that one field gone it draws, under the
   server's name. Nothing else of the row changes: a guide row's library
   section, an `Image` list and the rest were tried on paper and turned out
   not to matter.
2. **The proxy answers the title's page.** The app opens the row as it
   opens any item of the server's: `GET /library/metadata/{id}` (and for a
   show or a season `/library/metadata/{id}/children`), with the cloud's
   id, 24 hex digits where Plex's own are numbers. Plex has no such item
   and answers 404, which the app shows as an error. The proxy answers
   those two itself: the cloud's own page of the title, and its own list of
   what the title holds (a show's seasons, a season's episodes), in the
   container Plex gives a library item's page (`identifier:
   com.plexapp.plugins.library`), less what the app asked Plex to leave out
   (`excludeElements`) and with no `source` on a row.
3. **The app's own Watchlist button does the rest.** On that page the app
   shows its Watchlist button (the title's `guid` is Plex's own), and the
   press goes from the app to Plex's cloud with the member's account: no
   request for it reaches this server. A managed member has no other way
   to a Watchlist in that app. clustarr reads a Home's managed members'
   Watchlists with an import list (`spec.plex.accounts: managed`), so what
   a member lists there is asked for at that list's next sync.

Who gains this is the rule's `accounts`, as for any search, and an
account's share holds for a row and for a page alike (the page gives the
content rating; a season and an episode go by the show limits). The page
and the list are answered for every account the rule takes in, whatever
its app: they are asked of a row the proxy wrote, and the answer they
replace is an error. The owner's requests, a friend's under `managed`, a
title the share does not show and a cloud that does not answer are left to
Plex, whose 404 it is.

The cloud is asked for a page with nothing of the caller and no token. It
gives a page so for the better known titles only (12 of 40 on 2026-12-30)
and every page and list for an account, so what it refuses is asked again
with the server's own token, the owner's account: Plex then knows that
account asked for the title, and what the account did with it
(`userState`, a view count, a rating) is taken out of the answer. A
member's own token for this server is refused by the cloud and is never
sent. What the cloud said of a title is kept ten minutes.

Which apps are given such rows is a list in `pkg/plex/search/search.go`
(`asOwnPlatforms`, by `X-Plex-Platform`; `iOS` alone). An app is added
there when it has been seen, on an account on trial (below), to draw the
row, to open it and to draw the page: the one app given a row it could not
draw lost its whole screen. The tests in `pkg/plex/search/own_test.go` hold
each part of this with no trial set, and fail when one is taken out.

What keeps it working on a cluster: `mode: add` (and `accounts`) in the
chart's values, a manager that can reach `discover.provider.plex.tv` (not
`block-plex-tv`), and the server's own token for the pages the cloud keeps
for an account. To see it from outside: `result="added"` with
`platform="iOS"` in `clusterplex_search_requests_total`, and
`result="served"` in `clusterplex_search_title_requests_total` when a
member opens a title.

#### A trial, for the next app

`plex.discoverSearch.trial` is a trial of the cloud's titles in an app
that does not ask for them, and no setting of the chart's: it is written
into the config file (the `plex-config` ConfigMap's `config.yaml`) by hand
for as long as a trial runs, is read as the rest of the section is, and is
gone at the next render of the chart. It is how the rows and the page of
Plex for iOS were found (that app throws its screen away on a title as the
cloud wrote it, draws a row of the Live TV guide, which is no library item
either, and logs nothing of why), and it is how the next app is tried
before it is added to the rule: a row of the guide names a library section
(`librarySectionTitle`, `librarySectionID`, `librarySectionKey`), has an
`Image` list and a `summary` and no `source`; a cloud title has none of the
first three and names the Discover provider as its `source`, with a `slug`
and a `playableKey`; any of those can be given or taken by a step.

```yaml
plex:
  discoverSearch:
    mode: add
    accounts: managed
    trial:
      accounts: [123456]        # plex.tv account ids
      shape:
        - "-source"             # drop a field of the row's metadata
        - "+librarySectionTitle=On Plex"   # set one: JSON when it is JSON, else text
        - "+librarySectionID=0"
        - image                 # an Image list from thumb and art
        - genre                 # each Genre names its tag alone
```

An account the trial names, of those `accounts` takes in (never the
owner), gains the titles in a search that does not say
`includeExternalMedia=1` too, whatever app asks it: the same titles, held
back by the same share, each row's metadata put through the steps in
order, in place of the rule's own (so in Plex for iOS too, where the rule
would drop the `source`). With no step the rows are as the cloud wrote them
(what Plex for iOS fails on, and what a later version of it is measured
against). A step that is none refuses the whole section, which keeps the
last settings and is said once in the log. `result` is `trial` for such a
search; a search that asks for the titles is as it was, for the account
on trial as for anyone.

An account on trial is answered a title's page and list as any account
the rule takes in is, with the trial's steps on top: a row of a list goes
through `shape`, and `trial.page` lists steps for the page's metadata as
`shape` does for a row; `@field=value` there sets a field of the page's
container. No step is needed for Plex for iOS.

Every request that names a cloud title is counted,
`clusterplex_search_title_requests_total{platform,asked,result}` (`asked`
is `page`, `children` or `other`; `result` is `served`, or what left it to
Plex: `observed`, `not_taken`, `withheld`, `unknown`, `cloud_failed`,
`not_json`), and at debug logged by its method, its path with the ids left
out and the names of its parameters: what an app asks of such a title
besides its page (to play it, to mark it watched) is left to Plex, and is
read there. On the owner's phone the page, the seasons and the Watchlist
press brought the server nothing else that named the title.

Whether searches are looked at at all (`off` or not) is read at the
manager's start, since with something to look at the proxy ends TLS. Past
that the two values follow the config file, read again when it changed
as its `logging:` section is: `mode: off` then leaves every search to Plex,
and who gains the titles changes with no restart of the manager, which
would be a restart of Plex.

A title on a managed account's Watchlist is clustarr's to ask for: an
import list with `spec.plex.accounts: managed` reads the Watchlists of the
Home's managed members (by a profile switch on the owner's token), beside
the lists that read the owner's and friends'. Without such a list nothing
reads a member's.

## Live TV: clustarr's IPTVProviders as DVRs

With `plex.liveTV.enabled` the lease holder adds each of clustarr's
`IPTVProvider`s in `plex.clustarr.namespace` to Plex as DVRs (clustarr's
Live TV spec 2026-10-07 §6.1).

```yaml
plex:
  clustarr:
    namespace: clustarr-system
  liveTV:
    enabled: true
    language: eng              # the DVRs' guide language
    restartEvery: 10m          # PMS restarts on the other pods, at most this often
    staleGrabAfter: 5m         # a Live TV grab no player watches is ended after this
    guideRefreshWindow: "8-11" # the whole reload of a Plex cloud guide that runs short, in UTC hours; "none" turns it off
    guideLoadsInPostgres: false # the shim stages each guide load in PostgreSQL as PMS makes it ("Guide loads in PostgreSQL")
    cloudGuide: pms            # pms: PMS loads and refreshes Plex cloud guides; manager: the managers build them ("The managers build a cloud guide")
    cloudGuideBuild: job       # where a built guide is computed: job (a Job per build, off the Plex pod) or inProcess (the lease holder's manager)
    cloudGuideJob:             # the build Job's pod: resources, nodeSelector, tolerations, affinity, activeDeadlineSeconds (default 3600)
      resources: {requests: {cpu: 500m, memory: 768Mi}, limits: {memory: 2Gi}}
    severalPods: false         # Live TV on more than one Plex pod, for a deployment that records nothing ("Live TV runs on one Plex pod")
```

**Blocks.** PMS takes one device's channel map in one request, capped at
32 KiB of request line: about 454 channels (`docs/livetv-pms-calls.md`).
clustarr therefore splits a provider's channels into blocks of contiguous
numbers and publishes them in `status.blocks`. Each block is one emulated
HDHomeRun and one Plex DVR, with its own device ID, path, lineup and slice
of the guide. Its boundaries are sticky, so a channel rarely changes DVR and
keeps its recording rules.

**The address.** Plex registers each block at its `status.blocks[].uri`,
`http://<release>-livetv.<ns>.svc.cluster.local:80/hdhr/<deviceID>` on
clustarr's one `livetv` Service (`status.address`), which its network
namespace reaches as it reaches every cluster Service (ADR-0003). The tuner
tells the blocks apart by the path and builds every URL it hands out from
the `Host` PMS dialled, so every pod reaches every device the same way and
nothing in a Plex pod proxies or listens for Live TV (clustarr's
direct-tuners design, 2026-10-27; until then each pod proxied a link-local
port per block).

**What it does,** for each provider that is Ready and enabled, each block in
order:

1. **The Lease.** It takes, or renews, the Lease `livetv-<device id>` in
   clustarr's namespace, held as the server's `machineIdentifier`: one
   installation registers each block. A block another installation holds is
   reported (`DVRBlockOwned`) and skipped; if this Plex has that block's
   device too, the Event is a Warning, and the DVR is left for you to
   delete in one of the two. clustarr shows the holder as
   `status.blocks[].owner`. It keeps renewing the Lease while this Plex has
   the block's device: while the provider is not Ready or is disabled, and
   while PMS cannot be read.
2. **The device.** It registers the device at the block's URI, once. A
   device PMS already lists at that URI is never registered again:
   registering again is how duplicate and empty DVR rows arise. A device
   PMS lists with the block's device ID at any other URI -- the link-local
   address before 2026-10-27, a renamed release -- is clustarr's own at a
   stale address and is replaced: its DVRs and the device are deleted, then
   the block is registered at its URI and its DVR created
   (`DVRDeviceReplaced`). The DVR's recording rules go with it. Where PMS
   lists a device it just registered under another form of the URI, that
   form is kept as the device's (`DVRDeviceStoredElsewhere`, a Warning) and
   noted on the block's Lease (`livetv.clusterplex.io/registered`), so no
   later pass, and no later holder, replaces it again.
3. **The DVR.**
   - **A block on clustarr's XMLTV guide:** it creates the DVR over the
     block's guide (`<uri>/xmltv.xml`), a subset of the provider's feeds
     holding only the block's channels.
   - **A block on Plex's own guide** (`status.blocks[].lineup` set, a
     provider with `spec.plexGuide.enabled`): it creates the DVR with that
     Plex cloud (Gracenote) lineup, so Plex shows its own listings and the
     lineup's channel numbers. The block lists only the channels clustarr
     paired with the lineup's stations.
   - **A device whose DVR this Plex does not list,** though the database
     ties it to one (its `parentID`), gets no second DVR: the lease
     holder's Plex read its DVRs before another pod made that one. It
     records `DVRListStale` and restarts its own PMS, once; a DVR still
     unlisted after that restart is gone, and a new one is created.
4. **The channel map.** It saves the block's whole channel map whenever its
   `lineupHash` changes, in one request: Plex replaces the whole map on each
   save. An XMLTV block's map is Plex's own pairing
   (`/livetv/epg/channelmap`), each number with its guide channel; a Plex
   block's is clustarr's, read from the tuner at `<uri>/plexmap.json`. A
   map over 30,000 bytes is refused (`DVRChannelMapTooLarge`); clustarr's
   blocks keep under it.
5. **The guide.** It reloads an XMLTV block's guide whenever its
   `guideHash` changes. A map save rebuilds the guide, so no reload follows
   one. A Plex block's guide is Plex's own and is never reloaded.

What it saved is noted on the block's Lease (annotation
`livetv.clusterplex.io/saved`: the DVR and both hashes), so the next lease
holder, after a rolling update, saves and reloads nothing it need not. A
Lease that changes installation drops the note.

**While PMS loads a guide** (`/activities` lists `provider.epg.load`), it
deletes nothing, saves no map, reloads no guide and creates no DVR: a DVR
deleted during a load deadlocked PMS (recorded). It asks `/activities` again
before each of those, since PMS refreshes guides on its own. The step waits
for a later pass (`DVRWaitingForGuide`), 20 seconds on. Creating a DVR,
saving a map and reloading a guide each start a load, so a pass starts at
most one.

**What it manages:** only HDHomeRun devices carrying a live block's device
ID, or under the `/hdhr/` of a livetv Service a provider has named. Every
other tuner and DVR is left alone.

**The deletion exception:** this is the provisioner's one deletion (the
owner's ruling, 2026-10-07). It deletes:
- the DVR and device of a block no live provider names: a removed block, or
  a deleted provider's. That takes the DVR's recording rules with it;
- duplicate DVR rows on a managed device;
- ghosts: DVRs whose guide is under a livetv Service's `/hdhr/` but which
  list no device PMS has.

`enabled: false` deletes nothing; Plex shows the devices offline.

**The other pods.** With Live TV on there is one Plex pod unless
`severalPods` is set (below), and then this round finds no other pod to
restart. Each PMS reads its DVRs once, at its start, and no call
refreshes them (recorded). After a pass that created or deleted a DVR, the
lease holder restarts PMS on each other pod in turn, waiting for each to
answer for its library again, at most once per `restartEvery`
(`DVRPodsRestarted`). A channel-map save reaches the other pods without a
restart.

A pod whose in-place restart fails is handed back to its health watch,
which restarts Plex and, if it keeps failing, the pod.

**Events:** it records `DVRProvisioned`, `DVRChannelMapSaved`,
`DVRNeedsLineup`, `DVRBlockOwned`, `DVRDeviceReplaced`, `DVRDeviceStoredElsewhere`,
`DVRWaitingForGuide`, `DVRChannelMapTooLarge`, `DVRListStale`,
`DVRProvisionFailed`, `DVRRemoved` and `DVRPodsRestarted` as
`events.k8s.io` Events on the provider (`kubectl describe iptv`).
- **RBAC:** in clustarr's namespace the chart grants `get`, `list` and
  `watch` on `iptvproviders.clustarr.io`, `create` and `patch` on
  `events.k8s.io` Events, and `get`, `create` and `update` on
  `coordination.k8s.io` Leases. In Plex's namespace it grants `patch` on
  Pods, for the restart annotations.
- **Before the CRD exists:** the watch logs once and checks again every 5
  minutes. It never holds up the catalog watch.

**The calls** are recorded against the owner's PMS in
`docs/livetv-pms-calls.md`.

### Live TV runs on one Plex pod

With `plex.liveTV.enabled` the deployment holds one Plex pod. The chart
refuses `plex.replicas` above 1, and the manager of any pod past the
StatefulSet's first refuses to start, before its PMS does, for an install
the chart did not render (a kustomize base, a `kubectl scale`). The error
reads `plex.liveTV.enabled needs one Plex pod`.

The reason is that every PMS runs Live TV's background work on its own, and
PMS has no setting that turns it off:

- **Guide refreshes.** PMS refreshes each DVR's guide at its start when the
  guide reads stale, and on a timer 24 hours after its last refresh. The
  butler setting governs neither. Every pod reads and writes one guide, in
  PostgreSQL, and a refresh is not atomic (see "The guide, in PostgreSQL"
  below), so two at once leave holes or doubled airings.
- **Recordings.** The recording rules live in the shared library, but PMS
  keeps the grabs it schedules from them in memory, and the library has no
  table of them. A second PMS schedules and records every programme again.

Both were seen on the kind rig on 2026-11-09. A second pod's PMS began an
incremental refresh of the rig's cloud guide at its boot, beside the first,
and started a recording scheduler of its own (`Subscription: Initialized 2
schedulers`).

`severalPods: true` lifts both refusals. The guides then have one writer
(next section), but the recordings still have no owner: use it only for a
deployment that records nothing, or accept that each pod records every
rule. The converger reads only the lease holder's `/activities` before a
delete, a map save or a reload; the other pods' loads write only their
own files, so the shared guide is not at risk, but a DVR deleted while
another pod's PMS loads has not been tried.

**Playback across pods** needs the proxy tier (`proxy.enabled`), and is
proven only in its tests. A live session exists only in the Plex that tuned
it: the transcoder reads it from that PMS's own loopback
(`http://127.0.0.1:32400/livetv/sessions/<id>/...`), and any other PMS
answers 404. The tune names no session yet, so it lands wherever its client
hashes; the transcode that plays it has an id unrelated to the live
session's (PMS's own jobs, `pkg/video/testdata/plex-video-jobs.jsonl`), so a
hash would put it, and its segments, on another pod. The proxy therefore
finds the pod rather than hashing (`cmd/proxy/owners.go`): a request naming
a live session, in its path or as its `path=` or `key=` query parameter, goes
to the pod whose manager says its Plex lists that session
(`/internal/holds?live=<id>`, from PMS's `/livetv/sessions`), and the
transcode it starts is remembered there; a request naming only a transcode
goes to the pod listing it (`?transcode=<id>`, from `/transcode/sessions`).
Each proxy asks every pod at most once per session and remembers the answer
for ten minutes past its last use, a miss for two seconds. Not yet seen
with a real client: that a Live TV transcode names its live session in
`path=`, as the item key `/status/sessions` reports for it does.

What is not a reason: client sign-in. A pod without the plex.tv Lease still
reaches `servers.plex.tv`, where PMS checks a token it has not seen. On the
rig the second pod took the owner's account token at once and refused a
made-up one. See `pkg/plex/net`'s `DefaultBlockedHosts`.

### One pod writes the guides

With `severalPods`, or with `cloudGuide: manager`, only the plex.tv Lease
holder's PMS writes a guide. The PostgreSQL shim (plex-postgresql
`v1.3.17-clusterplex.55`, `PLEX_PG_GUIDE_WRITER_FILE`) runs a write on a
guide's connection only when the manager's file
`Plug-in Support/Databases/.clusterplex-guide-writer`, on the pod's own
volume, allows that guide's schema: `*` for every guide, `-epg_<uuid>` to
hold one back whatever else it says. A write it does not allow is held:
it is not sent, and PMS is told it ran, with the change count its text
implies and, for an insert, a made-up row id. Refusing it instead would
kill PMS's loader, as the statement timeout of 2026-11-04 did. On the kind
rig a PMS whose refresh met nothing but held writes ran all seven steps
and left the guide's rows as they were.

- **The holder's file** reads `*`, plus a `-epg_<uuid>` line for each guide
  the managers build. Every other pod's file is empty, so its PMS's
  refreshes and purges change nothing.
- **PMS waits for the election.** The manager takes its first turn at the
  Lease before PMS starts, and PMS's start waits up to 10 s for it, so the
  file PMS starts with says what the Lease says.
- **A new holder waits for its PMS.** A pod that takes the Lease while its
  PMS loads or refreshes a guide writes `*` only once that ends: a refresh
  whose first writes were held and whose last were not would delete
  airings it never inserted. Losing the Lease empties the file at once.
- **Only the holder copies a load.** Only it stages, swaps or copies a
  guide load, or sweeps staging schemas at its start. A load another pod's
  PMS makes stays in its own file. That PMS reopens the guide by name,
  which the shim serves from the shared schema.

With one Plex pod and `cloudGuide: pms` the file is not used, and every
write runs as before.

### The managers build a cloud guide

With `cloudGuide: manager` the managers build each Plex cloud guide (a
block with `status.blocks[].lineup`) from Plex's guide service,
`epg.provider.plex.tv`, the way PMS's own load builds it, and PMS writes
none of it
(`docs/superpowers/specs/2026-11-10-guide-writer-and-built-cloud-guide-design.md`).

- **What is fetched.** The lineup's stations, two weeks of each mapped
  channel's airings (one call per channel per week), and each show's and
  movie's own metadata, with the server's token. The answers are kept in
  `clusterplex.epg_cache`, a table in the library's database that every
  pod shares: grids for 6 hours, the lineup for a day, metadata for a week.
- **Who fetches.** The lease holder writes the build's plan to the cache.
  Every serving pod fetches its share of the plan's channels, by a
  consistent hash over the pods, and the holder fetches whatever is still
  missing after 5 minutes. The service limits each token, and every pod
  sends the same token, so the pods draw on one budget of 3 calls a second
  kept in a row of the library's database (`clusterplex.epg_budget`): each
  call claims the next slot, whatever each pod believes about the others,
  and a refusal (429) holds every pod for its `Retry-After`, a minute at
  least. PMS's own calls with the token, its refreshes, are not counted.
- **The build.** By default (`cloudGuideBuild: job`) the holder starts a
  Job for each build, named by the plan
  (`plex-guide-build-<dvr>-<plan hash>`), on the Plex image, as nobody,
  with the library database's settings and nothing else: no
  ServiceAccount token, no Plex token. The Job reads the plan and the
  answers from the cache and builds the guide into a staging schema cloned
  from the library's, with the live guide's sections, recording the build
  in `clusterplex.guide_builds` in the same transaction, while it holds the
  guide's lock. The holder waits for that record, then carries the live
  guide's playlists and viewing rows over and swaps the build into place,
  so PMS reads the old guide or the new one and nothing done in the guide
  during the build is lost. With `cloudGuideBuild: inProcess` the holder
  does all of it itself, beside PMS. Either way it then writes the DVR's
  provider row as PMS does after a refresh, so PMS's own start-up check
  finds the guide fresh.
- **The build Job's failures.** A holder that loses the lease while its Job
  runs leaves it running; the next holder sees the unfinished Job (or the
  staged build) at its first look, plans the same build, finds the Job by
  its name and waits for it, or takes the build it staged. The Job
  retries twice (`backoffLimit`), fails at once if the cached plan is no
  longer its own (exit 3), and is ended at `activeDeadlineSeconds`; a
  failed build leaves the old guide, and the holder tries again 15 minutes
  later, replacing the finished Job. A finished Job and its pod's log stay
  for 6 hours. The chart grants the manager `get`, `list`, `create` and
  `delete` on Jobs only when the build Job is in use.
- **When.** At a block's first map save and whenever its `lineupHash`
  moves; at the manager's start when the guide was never built or is a day
  old; and daily in `guideRefreshWindow`. A map save makes PMS start a load
  of its own, which the converger cancels, since the build replaces it.
- **How long.** A first build of a 248-channel lineup is about 500 grid
  calls and some thousands of metadata calls: the better part of an hour at
  that rate, as PMS's own first load is. A daily build fetches the new
  weeks and the new shows. The build itself, from the cache, takes about a
  minute at 248 channels in a Job peaking at 526-551 MiB (the kind rig,
  2026-11-10); in the holder it raised the manager from 80 MB to 603 MB,
  which is why it runs in a Job of its own sizing.

The rows are the ones PMS writes from the same answers, every column and
id (`hack/guidebuild` compares a build with a load PMS made; exact on the
rig, 2026-11-10), but for an `added_at` PMS stamps with its own clock as it
loads, which a build stamps with its own time.

### The managers build an XMLTV guide

With `xmltvGuide: manager` the managers build the guide of every DVR on an
XMLTV lineup (a block of clustarr's custom guides, whose device serves
`xmltv.xml`) and PMS writes none of it after its first fill
(`docs/superpowers/specs/2026-11-10-livetv-custom-guides-design.md` §5.8).

- **PMS's own load is the DVR's first fill.** A new DVR's first guide is
  the load PMS makes from the device's XMLTV; the converger lets it finish,
  since it is what pairs the device's numbers with the XMLTV's channels for
  the channel map.
- **The manager builds the rest.** Once the map is saved, the lease holder
  reads the device's `lineup.json` and its `xmltv.xml` from the tuner (the
  URL PMS loads), keeps the XMLTV in `clusterplex.epg_cache`, and builds the
  guide in the way and the place a built cloud guide is (`cloudGuideBuild`
  chooses the Job or the holder, and the Job's RBAC is granted when either
  guide mode is `manager`). It builds at once a DVR's guide that was
  never built, again when clustarr's guide hash for the block moves, but no
  sooner than 30 minutes after the last build (clustarr renders a block's
  XMLTV again on every guide-source change), and once a day otherwise. A
  new lease holder reads each guide's last build and the hash its plan
  carried, so it builds only what moved or aged. A build that fails is tried
  again 15 minutes later. An XMLTV with nothing left to air on the device's
  channels is refused as soon as it is fetched, before any build Job, and is
  never built over the guide the DVR has.
- **No reloads.** The converger posts no `reloadGuide` on a guide-hash
  move; the load PMS starts at a channel-map save is cancelled (but not
  while another of the provider's blocks still waits for its map: PMS does
  not say whose guide a load is, and a new DVR's first load is what pairs
  its map, so during a cutover that makes many DVRs PMS loads each); and a load
  PMS makes of the guide anyway is refused at its rename (the shim's swap
  request answers `skip the managers build this guide`), so it is not
  swapped in. Nor is the load it leaves in PMS's own file copied in, by the
  poll or at PMS's next start: once a build has installed a guide, only the
  next build replaces it (at PMS's start, and when a pod wins the lease,
  the guides a build installed are known from their schemas, before the
  converger names them). PMS's later writes
  to the guide are held, as for a built cloud guide.
- **PMS's own loads are cancelled as they start.** PMS loads a guide on its
  own account at its start and once a day (at `ButlerStartHour`; no setting
  stops it), into its SQLite load file, whose rename is then refused. When
  every DVR PMS has is a provider's one DVR on a built guide (PMS's
  activities do not say whose guide a load is), the lease holder follows
  PMS's activity notifications (`/:/eventsource/notifications?filters=activity`)
  and cancels such a load on its first event, and one already running when
  the stream opens; a provisioning pass cancels it too, but passes are ten
  minutes apart, and on talos the nightly load ran three minutes at one and
  a half cores each day before one came (2026-12-02). Nothing is cancelled
  while a pass runs, nor once any DVR's guide is PMS's own.
- **The writer trims what has aired** (`trimAired`, on unless set
  `false`). PMS purges an airing three hours after it ends, every five
  minutes, and on a built guide that purge's deletes are held like every
  other write: PMS is told they ran, finds the same airings at its next
  purge, and works through them all again, one small query at a time. On
  talos that was 28 CPU-seconds of PMS and 7 of PostgreSQL every five
  minutes for 2,530 airings, more by 500 airings each hour from three
  hours after a build until the next one (2026-12-02). So the lease holder
  takes them out itself, every five minutes and fifteen minutes ahead of
  PMS's three hours: the airing and its part, an episode or a movie with
  no airing left, a season with no episode, a show with no season, their
  taggings, and a channel's tagging on what no longer airs there; an item
  that keeps an airing has its count lowered. What is left is the guide a
  build at that moment would write from the same listings, and PMS's
  purge finds nothing. It applies to a built cloud guide the same way.
- **One writer.** The key turns on the single guide writer
  (`GuideWriter`), as `cloudGuide: manager` and `severalPods` do.

With `xmltvGuide: pms`, the default, PMS loads and refreshes an XMLTV
guide as it always did.

### The guide, in PostgreSQL

To PMS each DVR's guide is a database of its own:
`Plug-in Support/Databases/tv.plex.providers.epg.<provider>-<DVR uuid>.db`,
with the library's schema. The shim serves it from the schema
`epg_<uuid without dashes>` in the library's database. Every pod therefore
reads one guide, and a replaced pod starts with it. Before this, each pod's
guide was a SQLite file on its emptyDir. On talos, 2026-10-20, plex-0 read
"Unknown Airing" on every channel after its pod was replaced.

- **Before each PMS start,** the manager makes the schema of each DVR the
  library lists, as a copy of the library schema's structure: its tables,
  sequences, views and triggers, without the spelling-vocabulary triggers.
  It then replaces the guide's file with a shadow, as it does the library's.
- **A guide load never passes through the shim.** PMS copies its bundled
  database to `<guide>-loading.db`, fills it, and renames it onto the
  guide's file. The shim goes by file name, so the load stays in SQLite.
- **The manager copies each load into the schema.** Every 30 seconds each
  pod copies a guide file its PMS changed. The copy fills a staging schema,
  which then takes the guide schema's name, so PMS reads the old guide or
  the new one and never waits.
  - A file holding no airings (the shadow) is not copied.
  - Nor is a file modified before the schema's last copy, such as another
    pod's older load.
  - A load not yet copied when PMS restarts is copied before the shadow
    replaces it.
- **A guide with no airings** is reloaded by the lease holder, at most
  hourly.
- **A DVR created while PMS runs** gets a SQLite guide, because the shim
  finds no schema for it. Its first load is copied into a new schema, and
  this PMS keeps reading the file until it reopens the guide.

### The cloud guide's refresh, and the reload that backs it up

A block on one of Plex's own lineups (an IPTVProvider's `spec.plexGuide`)
has a guide only PMS's nightly refresh extends: the `RefreshEpgGuides`
butler task, which cluster-plex keeps on when `plex.liveTV.enabled` is set
(every other butler task stays off, since each pod runs its own copy of
the scheduler; with one Plex pod per installation, as the HTTPRoute
requires, no two pods refresh the one shared guide at once). The refresh is
incremental (`DvrIncrementalEpgLoader`, a cluster-plex default): it reads
the guide it holds, skips the two-day chunks it has and fetches the rest,
about ten minutes for 248 channels, where a channel-map save or a
`reloadGuide` rebuilds the whole guide in half an hour at a core. It runs
in PMS's maintenance window, `ButlerStartHour` to `ButlerEndHour` in the
pod's time, which is UTC; declare both under `plex.preferences` for the
small hours of your own zone (8 and 11 for US Central standard time).
The task cannot be run by hand: `POST /butler/RefreshEpgGuides` answers
200 and does nothing outside its schedule.

Until 2026-11-04 no such refresh ever completed here. The task was off,
and when a refresh did run (PMS starts one at boot when the DVR's chunk
state is stale) its first step, one SELECT streaming every item of the
guide with its airings, parts, parent and grandparent, outlived the shim's
five-minute statement timeout; PostgreSQL cancelled it, the loader died
with an uncaught exception, and the "Refreshing guide data, Initializing
0%" activity sat until the next restart. plex-postgresql
`v1.3.17-clusterplex.46` runs a guide's connection with no timeout.

The lease holder backs the refresh up: in `guideRefreshWindow`, UTC hours
`start-end` (default `8-11`), a cloud guide whose latest airing ends
within seven days, so a week of refreshes has not extended it, is
reloaded whole (`POST /livetv/dvrs/<key>/reloadGuide`), never while PMS
loads a guide, nor while a recording or Live TV session runs (a
`grabber.grab` activity), which is recorded once as
`DVRGuideRefreshWaiting` and tried again on the next pass. The guide's
reach is read from its schema: PMS moves the DVR's `refreshedAt` at the
end of any refresh, a cancelled or failed one too, so it says a refresh
ended, not that the guide is whole. `none` turns the fallback off.

With `cloudGuide: manager` none of this applies to a cloud guide: the
managers build it daily in `guideRefreshWindow` instead of asking for a
reload, and the shim holds PMS's own refreshes of it ("The managers build
a cloud guide" above). The butler task stays on for the guides PMS still writes.

### Guide loads in PostgreSQL

PMS builds every guide load in `<guide>-loading.db`, a copy of its bundled
template, and renames it onto the guide when the load ends. With
`guideLoadsInPostgres` the shim (`PLEX_PG_GUIDE_LOADS`) asks the manager
over the guide socket to stage the load as PMS opens that file: the
manager marks the guide's staging schema `epg_<uuid>_next` as loading,
clones it from the library's schema first if none was made ahead (about
3 s), and writes a shadow over the template PMS copied, so PMS loads into
PostgreSQL through the shim, runs none of its migrations (the clone
records every one) and keeps nothing of the guide in SQLite. At PMS's
rename the shim's hook asks for the swap, and the manager analyzes the
staging schema and renames it into place (milliseconds, where copying a
cloud guide's load took 35 s); PMS's rename then moves the shadow onto the
guide. A stage the manager cannot answer within 45 s, or refuses, leaves
that load in SQLite, copied at its rename as before. A rename the manager
never answered leaves the finished load in the staging schema, which the
poll swaps in once the guide file carries the load file's inode (PMS's
rename moves the file, inode and all); a load that failed, its file
removed by PMS, has its staging schema cloned clean again by the poll. Every shadow the manager builds
carries the SQLite `application_id` `CLPX`, which is how a staged load's
file is told from PMS's template
(`docs/superpowers/specs/2026-11-04-guide-loads-in-postgresql-design.md`).

Off, a load is made in the SQLite file and copied into its schema at the
rename (`docs/superpowers/specs/2026-10-21-guide-loads-copied-at-rename-design.md`).
The setting is off by default until a release has run a load on the
standalone rig.

### Grabs no player watches

PMS ends a Live TV grab only when its client reports that playback
stopped ("Recorder: No more consumers"). Stopping the client's transcode
doesn't end it. A client that is killed or loses its network mid-play
reports nothing, so its grab keeps one of the device's tuners until PMS
restarts.

On talos, 2026-10-20, one such grab held the only tuner for six hours:
- every tune waited PMS's 300 seconds for a tuner, then failed with
  `Recorder: Error 23 (Tuner in use by another process)`;
- the client showed "The recording conflicts with other recordings";
- each failed tune stayed listed in `/livetv/sessions` and held the tuner
  in turn.

Every pod therefore looks at its own PMS every 30 seconds
(`pkg/plex/livetv.StaleGrabs`):
- A **Live TV grab** is a `grabber.grab` activity whose subtitle begins
  "Live TV - Session". Its `Context.transcode_session` names its live
  session.
- The grab counts as **watched** while `/status/sessions` lists that live
  session, by its key or its item's ratingKey.
- **A grab unwatched for `staleGrabAfter`** (default 5m) has its activity
  cancelled (`DELETE /activities/<uuid>`), which ends the grab and its
  live session.
- **Two other ways to end a grab don't work:** `DELETE
  /livetv/sessions/<id>` answers 404, and a stopped timeline from another
  client is ignored.
- **A DVR recording**, whose subtitle is the programme's title, runs with
  no player by design and is never touched.

The counter is `clusterplex_livetv_stale_grabs_ended_total`.

### The audio decoders a tune needs

Plex's transcoder ships without most audio decoders: AAC, MP2 and MP3 among
them. PMS downloads each one from plex.tv into `Codecs/` on the config
volume, in one folder per transcoder build and platform
(`Codecs/a336ba9-16a9aaf440ee9a92b75f070b-linux-aarch64/`). It does so only
when it starts a transcode of a file it has analysed and found to need one.

PMS never analyses a Live TV stream, so a tune never downloads a decoder.
Without one, every tune of a channel with that audio fails:
- the transcoder logs `[stream_segment,ssegment] sample rate not set` and
  exits 234;
- PMS logs `Recorder: Error 16`;
- the client shows "Could not tune channel. Please check your tuner or
  antenna".

A Codecs folder lacks the decoders when:
- the config volume is new;
- PMS has upgraded into a new folder;
- the pods run on a new architecture.

talos's arm64 Plex was the third case: it had no AAC decoder until
2026-10-20.

**The prefetch.** The lease holder therefore has PMS download them itself
(`pkg/plex/codecs`), once PMS answers for its library. For each codec in
`--plex-codec-prefetch` (default `aac,ac3,eac3,mp2,mp3`, the codecs Live TV
streams carry; `none` turns it off):

1. It takes a movie or episode whose first audio track is that codec and
   whose video is H.264 or HEVC.
2. It asks PMS for an HLS transcode that copies the video and converts the
   audio, as "Plex for Android (TV)" with HEVC appended to its profile. Plex
   Web's profile copies H.264 alone, and a decision that converts the video
   is refused: it would be a real-time transcode that fetches no decoder.
3. It fetches the transcode's first segment, then stops the transcode. The
   transcoder cannot write a segment without the decoder, and only a served
   segment proves anything: PMS's variant playlist lists every segment of
   the file from the start, 715 for a two-hour film.

Under PMS 1.43.4 that profile copies H.264 and HEVC Main 10 beside AAC,
AC-3, E-AC-3, DTS, TrueHD, FLAC and Opus. PMS still refuses to copy a few
files, Hi10P H.264 among them, so up to five items are tried per codec,
each costing one decision.

**E-AC-3** is the exception. PMS decodes it through its EasyAudioEncoder
rather than a downloaded library, and the same transcode proves that
EasyAudioEncoder runs.

**Licensing.** The decoders are Plex's own downloads for this server. Nothing
ships or copies one, which also keeps them matched to the transcoder build
PMS is running.

**What it records.** What it fetched, it records per platform and PMS version
in `Codecs/.clusterplex-prefetch.json`. A later lease holder fetches nothing
again until the version changes, since a new PMS version may use a new
folder.

**Codecs it cannot fetch.**
- A codec that no item carries as its first audio track is left for PMS to
  fetch on first use, as before. MP2 and MP3 rarely appear in a movie
  library.
- A codec whose transcode fails is tried again after 30 seconds, then after
  waits that double up to an hour.

**Where it runs.** Only on the lease holder, because only the lease holder
reaches plex.tv, and never under `--block-plex-tv`. Pods of a second
architecture share the volume but get their decoders only when one of them
holds the Lease.

**Adding codecs.** A codec named here also helps library playback on the
other pods: a decoder they download on demand needs plex.tv, which only the
lease holder reaches. Add `dca` and `truehd` if the library holds them:

```yaml
plex-codec-prefetch: [aac, ac3, eac3, mp2, mp3, dca, truehd]
```

The chart's value is `plex.codecPrefetch`.

## The remux pool

Plex Web's DASH streams run on the remux pool rather than on Plex's
transcoder (ADR-0007). The manager finds the pool's pods by label and dials
their gRPC port:

| Flag | Default | |
| --- | --- | --- |
| `--remux-selector` | `app=plex-remux` | Label selector of the pool's pods. Empty turns the pool off: every browser stream stays on Plex's transcoder. The chart renders it empty when `remux.enabled` is false. |
| `--remux-port` | `50052` | The remux workers' gRPC port. |

With no ready remux pod, or for any job the pool refuses, Plex's transcoder
runs the stream as before.

## The GPU pool

Every video conversion Plex is asked for runs on the GPU pool: an Intel GPU,
encoding with QSV in process (ADR-0010), or on the CPU pool beside it (below,
amended 2026-11-10). That covers Live TV and library playback from any
client, downloads, Optimize and the DVR's convert-while-recording. There is
no fallback to Plex's node. A conversion no pool can take is refused and
never runs there, so the player shows a playback error.

| Flag | Default | |
| --- | --- | --- |
| `--video-selector` | `app=plex-video-transcode` | Label selector of the pool's pods. Empty turns the pool off, and every video conversion is refused. The chart renders it empty when `videoTranscode.enabled` is false. |
| `--video-port` | `50053` | The pool's gRPC port. |
| `--video-lease-name` | `cluster-plex-video-transcodes` | The Lease, in the manager's namespace, that counts live conversions. clustarr's transcode admission admits nothing to its Intel class while the count is above zero (clustarr's `manager.videoTranscodeLease`, `<namespace>/<name>`). |
| `--video-cpu-selector` | (empty) | Label selector of the CPU pool's pods (libx264). Empty leaves no CPU pool. The chart renders `app=plex-video-transcode-cpu` with `videoTranscode.cpu.enabled`. |
| `--video-cpu-when` | `clustarr-busy` | When the CPU pool is asked before the GPU pool: `clustarr-busy` (clustarr's intel-work Lease is fresh and above zero), `always`, `never`. Either way each pool is the other's second chance when full. |
| `--clustarr-work-lease` | (empty) | clustarr's intel-work Lease, `<namespace>/<name>`, read under `clustarr-busy` for every conversion. Empty is never first. A Lease that cannot be read (RBAC, absent, stale) is not busy: the GPU pool is asked first, and the failure is logged, never a refusal. |

The chart's values:

| Value | Default | |
| --- | --- | --- |
| `videoTranscode.enabled` | `false` | Run the pool. |
| `videoTranscode.image` | `ghcr.io/mediactl/cluster-plex-video` | The tag defaults to the chart's `appVersion`. |
| `videoTranscode.replicas` | `1` | One pod per GPU. |
| `videoTranscode.maxJobs` | `3` | Conversions per pod. A whole-file job (a download, Optimize) never takes the last free slot. |
| `videoTranscode.encoder` | `h264_qsv` | `libx264` encodes and scales on the CPU, with no GPU needed. |
| `videoTranscode.renderNode` | `/dev/dri/renderD128` | The GPU's render node in the pod. |
| `videoTranscode.renderGroups` | `[]` | The group that owns the render node, as `supplementalGroups`. Leave it empty where the node is `0666`. |
| `videoTranscode.gpu` | `{resource: gpu.intel.com/i915, count: 1}` | The device plugin's resource, added to the container's limits. |
| `videoTranscode.affinity` | required `intel.feature.node.kubernetes.io/gpu=true` | NFD's Intel rule. `nodeSelector` and `tolerations` are also available. |
| `videoTranscode.resources` | 2 CPU, 2Gi requested; 4Gi limit | Outputs are muxed in memory. |
| `videoTranscode.inputs.sizeLimit` | `64Mi` | The memory-backed `emptyDir` that holds a subtitle streamed for burn-in. |
| `videoTranscode.leaseName` | `cluster-plex-video-transcodes` | Rendered into `--video-lease-name`. |
| `videoTranscode.cpu.enabled` | `false` | Run the CPU pool beside the GPU pool (it needs `videoTranscode.enabled`). |
| `videoTranscode.cpu.replicas` | `1` | Pods. |
| `videoTranscode.cpu.maxJobs` | `2` | Conversions per pod: two saturate eight cores at about 3x real time each (the design's measurements on a 2026 NUC). |
| `videoTranscode.cpu.resources` | 3 CPU, 2Gi requested; 8 CPU, 4Gi limit | A conversion runs on every core the limit allows. |
| `videoTranscode.cpu.affinity` | `{}` | Pin the pool to the node with the cores: a required `kubernetes.io/hostname` term. Empty renders no affinity, and NOTES says so. `nodeSelector` and `tolerations` are also available. |
| `videoTranscode.cpu.when` | `clustarr-busy` | Rendered into `--video-cpu-when`. |
| `videoTranscode.cpu.sources` | `[h264, mpeg2video]` | The codecs a pod takes (`--sources`); a source beyond them is passed over to the GPU pool before any output. Empty takes every codec. |
| `videoTranscode.cpu.maxSourcePixels` | `2073600` | The most pixels a source frame may carry (`--max-source-pixels`; 1080p, with 1088 coded lines allowed). `0` takes any size. |
| `videoTranscode.cpu.hdr` | `false` | Take an HDR source (renders `--no-hdr` when false). |
| `videoTranscode.cpu.threads` | `8` | libx264's threads (`--threads`): the CPU limit. |
| `videoTranscode.cpu.clustarrWorkLease` | (empty) | clustarr's intel-work Lease, `<namespace>/<name>`, rendered into `--clustarr-work-lease`. Empty derives `<plex.clustarr.namespace>/clustarr-intel-work` when `plex.clustarr.enabled`, else names none. The `clustarr-reader` Role grants its `get` by name in `plex.clustarr.namespace`; a Lease elsewhere needs a grant of your own. |

A pod is ready only once its device has passed the start-up measure (an
h264_qsv encode through vpp_qsv, plus a VA-API decode of each format), and
stays ready while full: a seek restarts its session in the session's own
slot, and a new session a full pod refuses is passed to the next pod or
refused `full`. A pod whose device fails the measure exits, so the kubelet
restarts it with backoff. A conversion that outlives its stream by 5 s (a
GPU call that never returns) is abandoned and its slot freed; four still
running fail `/healthz`, and the kubelet restarts the pod. With kustomize, add the component
`k8s/components/video-transcode`.

### The CPU pool

The CPU pool (`videoTranscode.cpu`, `docs/superpowers/specs/2026-11-10-cpu-video-route-design.md`)
is a second pool of the same image running libx264, pinned to a node with
cores to spare, so Plex's conversions leave the Intel GPU's video engines to
clustarr's transcodes while clustarr has work for them. For each conversion
the manager orders the two pools: the CPU pool first while
`--video-cpu-when` says so (`clustarr-busy` reads clustarr's intel-work Lease,
which clustarr's admission renews every 10 s while its Intel class has
files running, queued or waiting; `always`; `never`), the GPU pool first
otherwise, and each is the other's second chance when every pod of the first
is full. A whole-file job (a download, Optimize, a DVR conversion) and a job
Plex asks to tone-map are the GPU pool's alone. The manager never probes the
file: the CPU pod judges the source as it opens it, against `--sources`,
`--max-source-pixels` and `--no-hdr`, and passes a source beyond them back
(gRPC `FailedPrecondition`, before any output), so the next pool runs it with
its streamed input pumped again from its first byte. A job no pool takes is
refused `full` when any pod was full, else `no-pool`; a pod that dies after
accepting is `worker-error`, never a pass-over. Only a GPU conversion is
counted in the `--video-lease-name` Lease. `clusterplex_video_conversions_total{pool}`
counts the conversions by the pool that took them and
`clusterplex_video_pool_passed_over_total{pool,reason}` the pass-overs
(`full`, `ineligible`). Measured on a 2026 NUC's eight cores, a 1080p60
H.264 stream to 720p30 runs at 8.2x real time on one job and two together at
3.5x each, with the first segment about a third of a second later than the
GPU's (0.55 s against 0.22 s from a cold start; eight segments in 1.8 s
against 0.62 s) and a VMAF the viewer cannot tell apart; the design's
"Measured" section has the numbers.
There is no kustomize component for the CPU pool yet.

## Applying a change

The manager reads its configuration once, at startup. Editing the ConfigMap
updates the mounted file but does not affect a running manager. Roll the
StatefulSet to pick up a change:

```bash
kubectl rollout restart statefulset/plex -n media
```
