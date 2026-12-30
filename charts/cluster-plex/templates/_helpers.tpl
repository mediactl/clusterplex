{{- define "cluster-plex.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
The prefix of every resource name. The release name by default, as before;
fullnameOverride lets a parent chart install this one beside its own
resources (clustarr's chart sets "plex").
*/}}
{{- define "cluster-plex.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
A value rendered as a template, so a parent chart can name its own
resources ("{{ .Release.Name }}-plex-db-rw"). Call with (list $value $).
*/}}
{{- define "cluster-plex.tpl" -}}
{{- tpl (toString (index . 0)) (index . 1) -}}
{{- end -}}

{{/*
The ConfigMap of the library's init SQL (templates/postgres-init-sql.yaml),
or nothing when the chart renders none: the name a Cluster's
bootstrap.initdb.postInitApplicationSQLRefs gives, with each of
cluster-plex.postgresInitSQLKeys in turn. A parent chart that declares the
Cluster reads both.
*/}}
{{- define "cluster-plex.postgresInitSQL" -}}
{{- if and .Values.postgres.cnpg.enabled (eq (toString .Values.postgres.schema) "plex") (.Files.Glob "files/postgres-init-sql/*.sql") -}}
{{- include "cluster-plex.fullname" . -}}-postgres-init-sql
{{- end -}}
{{- end -}}

{{/* The keys of that ConfigMap in the order they are to run, one a line. */}}
{{- define "cluster-plex.postgresInitSQLKeys" -}}
{{- range $path, $_ := .Files.Glob "files/postgres-init-sql/*.sql" }}
{{ base $path }}
{{- end }}
{{- end -}}

{{/* The library's claim: storage.media.existingClaim (a template), else <fullname>-media. */}}
{{- define "cluster-plex.mediaClaim" -}}
{{- with .Values.storage.media.existingClaim -}}
{{- include "cluster-plex.tpl" (list . $) -}}
{{- else -}}
{{- include "cluster-plex.fullname" . -}}-media
{{- end -}}
{{- end -}}

{{/* clustarr's namespace: plex.clustarr.namespace (a template), else this release's. */}}
{{- define "cluster-plex.clustarrNamespace" -}}
{{- with .Values.plex.clustarr.namespace -}}
{{- include "cluster-plex.tpl" (list . $) -}}
{{- else -}}
{{- .Release.Namespace -}}
{{- end -}}
{{- end -}}

{{- define "cluster-plex.labels" -}}
app.kubernetes.io/name: {{ include "cluster-plex.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{- define "cluster-plex.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}

{{/*
externalTrafficPolicy for a LoadBalancer Service: Local, and nothing else.
Call with (list $given $key $reason). Under Cluster, kube-proxy forwards to
pods on other nodes and replaces the source address with a node's. For the
client Service that breaks the session pinning, which hashes the client's
address; for the media proxy's it also hairpins media across the links that
tier exists to scale. A property of the design, not a preference, so the
chart refuses to render it overridden.
*/}}
{{- define "cluster-plex.externalTrafficPolicy" -}}
{{- $given := default "Local" (index . 0) -}}
{{- if ne $given "Local" -}}
{{- fail (printf "%s must be Local: %s" (index . 1) (index . 2)) -}}
{{- end -}}
Local
{{- end -}}

{{/*
Values chart 0.3.0 moved. Each would otherwise be dropped without a word, and
the first one is the failure docs/configuration.md warns about: Plex then
advertises another address, which works until a client signs in.
*/}}
{{- define "cluster-plex.validate" -}}
{{- if .Values.proxy.externalURL -}}
{{- fail "proxy.externalURL moved to plex.externalURL in chart 0.3.0: it is the address Plex advertises, whatever is in front" -}}
{{- end -}}
{{- if and (not .Values.proxy.enabled) (or .Values.proxy.service.loadBalancerIP .Values.proxy.service.annotations) -}}
{{- fail "proxy.service.* is the media proxy's own Service since chart 0.3.0, rendered only with proxy.enabled; the Service clients connect to is configured under service.*" -}}
{{- end -}}
{{- /* Live TV holds the deployment to one Plex pod: every PMS refreshes the
       guides and records the recording rules on its own, against the one
       guide and the one set of rules the pods share, and PMS has no setting
       to turn either off (the kind rig, 2026-11-09). The manager refuses a
       second pod too, for installs this chart did not render. */}}
{{- if and (dig "liveTV" "enabled" false .Values.plex) (not (dig "liveTV" "severalPods" false .Values.plex)) (gt (int .Values.plex.replicas) 1) -}}
{{- fail (printf "plex.liveTV.enabled needs plex.replicas 1 (it is %v): every PMS refreshes Live TV's guides and records its recording rules on its own, so a second pod refreshes the one shared guide beside the first and records every programme again; set plex.liveTV.severalPods if nothing is recorded (docs/configuration.md, \"Live TV runs on one Plex pod\")" .Values.plex.replicas) -}}
{{- end -}}
{{- /* A CPU video pool under the default when, clustarr-busy, reads clustarr's
       intel-work Lease; with none to read it would never be asked first and
       say nothing, so the chart says so here. */}}
{{- if and .Values.videoTranscode.enabled .Values.videoTranscode.cpu.enabled (eq .Values.videoTranscode.cpu.when "clustarr-busy") (not (include "cluster-plex.clustarrWorkLease" .)) -}}
{{- fail "videoTranscode.cpu.when is clustarr-busy but there is no Lease to read, so the CPU pool would never be asked first: set plex.clustarr.enabled (the Lease is derived as <plex.clustarr.namespace>/clustarr-intel-work), name one in videoTranscode.cpu.clustarrWorkLease, or set videoTranscode.cpu.when to always or never" -}}
{{- end -}}
{{- if .Values.httpRoute.enabled -}}
{{- if not .Values.httpRoute.parentRefs -}}
{{- fail "httpRoute.enabled needs httpRoute.parentRefs: the Gateway (name, namespace, and sectionName for one listener) the route attaches to; a route with no parent is attached to nothing" -}}
{{- end -}}
{{- /* Several Plex pods behind a Gateway need the proxy tier: Envoy spreads
       requests round robin, and only the proxy's hash of the session keeps a
       transcode's segments on the pod that made them. */}}
{{- if and (gt (int .Values.plex.replicas) 1) (not .Values.proxy.enabled) -}}
{{- fail (printf "httpRoute.enabled needs plex.replicas 1 (it is %v) or proxy.enabled: through a Gateway every client arrives from the Gateway's own address, so the client Service's ClientIP affinity pins all of them to one pod and a session spread across pods loses its transcode (ADR-0005). Set proxy.enabled to route the Gateway through the proxy tier, which pins each session by its identifiers, or reach several Plex pods through the LoadBalancer Service instead" .Values.plex.replicas) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
clustarr's intel-work Lease the CPU video route reads, <namespace>/<name>:
videoTranscode.cpu.clustarrWorkLease, else the one clustarr's chart names
in plex.clustarr.namespace when plex.clustarr.enabled, else none.
*/}}
{{- define "cluster-plex.clustarrWorkLease" -}}
{{- if .Values.videoTranscode.cpu.clustarrWorkLease -}}
{{- .Values.videoTranscode.cpu.clustarrWorkLease -}}
{{- else if .Values.plex.clustarr.enabled -}}
{{- include "cluster-plex.clustarrNamespace" . }}/clustarr-intel-work
{{- end -}}
{{- end -}}
