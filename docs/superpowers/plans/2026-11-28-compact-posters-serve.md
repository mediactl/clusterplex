# Compact posters: `serve` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** With `plex.compactPosters.mode: serve`, the manager's proxy answers a small poster request with clustarr's compact rendition, scaled as Plex would have scaled the regular one, and declines (Plex answers) whenever anything is not certain.

**Architecture:** `pkg/plexposters` gains a `Server` whose `Divert` runs the checks of the design's §5.4 in order: understood request, small by a rule, the row shows a poster with a compact twin, Plex would serve this client, the twin's bytes are at hand. It then scales and answers with Plex's own headers. The `Observer` keeps counting every request; the server adds a second counter for what it did. `cmd/manager` builds the server when the mode is `serve`.

**Tech Stack:** Go, `net/http`, `image/jpeg`, `golang.org/x/image/draw` (new dependency), pgx, Prometheus client.

**Spec:** `../clustarr/docs/superpowers/specs/2026-11-27-compact-posters-design.md`, §5.4 and §5.4.1 (the iOS observation and the owner's "By size alone").

## Global Constraints

- Declining is always safe and is the answer to every doubt: `Divert` returns `nil, false` and Plex serves what it holds.
- A rule is `maxWidth` only (owner, 2026-11-28: "By size alone"). No platform is read to decide.
- Understood parameters: `width`, `height`, `minSize`, `upscale`, `format`, `url`, and any `X-Plex-*`. Any other parameter declines. `format` absent or `jpeg` is answered; any other value declines.
- A client's token is never logged, never a metric label, never stored: a cache keys on its SHA-256.
- No title, item key or path is a metric label or in a log line.
- The answer's status and headers are Plex's for the same request (talos, PMS 1.43.5, 2026-11-28): `200`, `X-Plex-Protocol: 1.0`, `Content-Type: image/jpeg`, `Content-Length`, `Cache-Control: max-age=259200`; no validator.
- The answer's size is Plex's for the same request, from a 500 x 735 source: box 360 x 360 with `minSize=1` is 360 x 529 (cover); with `minSize=0` or absent, 245 x 360 (fit); box 360 x 200 with `minSize=1` is 360 x 529; box 2000 x 2000 is 500 x 735 (never scaled up).
- Every HTTP body is read through a cap. Caches are bounded in bytes or entries.
- `go.mod` has another session's uncommitted change: add `golang.org/x/image` only after that session has committed, and never run `go mod tidy` beside it.
- A Plex restart is needed to switch the mode (the manager reads its configuration at start): announced, at a quiet time, at the owner's word.

## Review Focus

- **A grid's burst.** A phone's grid asks for about 70 posters at once. Expected: all answered compact on a cold cache, none declined for time, since a declined one is the regular poster kept by the phone for three days beside compact neighbours. Task 6 (one fetch per twin however many ask) and Task 7 (budget) own it.
- **A shared user.** A token that Plex would refuse the item must never get the twin. Expected: declined, and the refusal remembered briefly so the grid does not ask Plex 70 times. Task 5.
- **clustarr's UI down or slow.** Expected: declines, no error to the client, one warning when it begins. Tasks 6 and 7.
- **The poster changed since the list was read.** The row's name is the SHA-1 of the URL with its `?v=` digest, so a new regular poster has no entry until the list is read again. Expected: declined for that minute, never the old twin. Task 7's test builds this.
- **The token in the query.** Other clients send `X-Plex-Token` in the query. Expected: served the same. Task 5.

---

### Task 1: The request says its format and whether it is understood

**Files:**
- Modify: `pkg/plexposters/request.go`
- Test: `pkg/plexposters/request_test.go` (create)

**Interfaces:**
- Produces: `Request.Format string` (the `format` parameter as sent, cut to 48 runes); `Request.Understood bool` (every parameter is one of the Global Constraints' list); `Request.Cover() bool` (`MinSize == "1"`).

- [ ] **Step 1: Write the failing test** `TestParseSaysWhatAServerNeeds`, table-driven over a request built with `httptest.NewRequest`:
  - the phone's grid, `?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1700000000`: `Format "jpeg"`, `Understood true`, `Cover() true`, `Item 42`
  - the same with `minSize=0`: `Cover() false`
  - with `&X-Plex-Token=t&X-Plex-Platform=Chrome`: `Understood true`
  - with `&blur=20`: `Understood false`
  - with `&format=png`: `Format "png"`, `Understood true`
- [ ] **Step 2:** Run `go test ./pkg/plexposters/ -run TestParseSaysWhatAServerNeeds`. Expected: FAIL, `Format` undefined.
- [ ] **Step 3:** Add the two fields and `Cover` in `Parse`; a parameter name is understood when it is in the list or has the prefix `X-Plex-`.
- [ ] **Step 4:** Run the package's tests. Expected: PASS.
- [ ] **Step 5:** Commit `plexposters: a request says its format and whether every parameter is one a server understands`.

### Task 2: Rules in the configuration and the chart

**Files:**
- Modify: `cmd/manager/posters.go`, `charts/cluster-plex/values.yaml`, `charts/cluster-plex/templates/storage.yaml`, `charts/cluster-plex/Chart.yaml` (version 0.6.14), `docs/configuration.md`
- Create: `pkg/plexposters/rules.go`
- Test: `pkg/plexposters/rules_test.go`, `cmd/manager/posters_test.go`

**Interfaces:**
- Produces: `plexposters.Rule{MaxWidth int}`; `plexposters.Small(r Request, rules []Rule) bool` (true when `r.Width > 0` and `r.Width <= MaxWidth` of any rule); `CompactPostersConfig.Rules []plexposters.Rule` (`mapstructure:"rules"`, key `maxWidth`).

- [ ] **Step 1: Failing tests.** `TestSmall`: width 360 under `{450}` true; 450 true; 451 false; 0 false; no rules false; `{200},{450}` with 360 true. `TestLoadCompactPosters`: `mode: serve` with `rules: [{maxWidth: 450}]` loads; `serve` with no rule is an error naming `plex.compactPosters.rules`; a rule with `maxWidth` 0 or negative is an error; `observe` with rules loads.
- [ ] **Step 2:** Run both. Expected: FAIL.
- [ ] **Step 3:** Implement. Chart: `plex.compactPosters.rules` defaults to `[{maxWidth: 450}]` and renders under `compactPosters:` in `storage.yaml`; the values comment loses "serve is not built yet".
- [ ] **Step 4:** Run the tests, then `helm template charts/cluster-plex --set plex.compactPosters.mode=serve | grep -A4 compactPosters`. Expected: PASS; `mode: "serve"` and `- maxWidth: 450`.
- [ ] **Step 5:** Commit `chart, manager: plex.compactPosters.rules -- a rule is a maxWidth (owner, 2026-11-28: "By size alone")`.

### Task 3: Scaling as Plex scales

**Files:**
- Create: `pkg/plexposters/scale.go`
- Test: `pkg/plexposters/scale_test.go`
- Modify: `go.mod`, `go.sum` (`golang.org/x/image`, see Global Constraints)

**Interfaces:**
- Produces: `OutSize(srcW, srcH, boxW, boxH int, cover bool) (w, h int)`; `Scaled(src image.Image, boxW, boxH int, cover bool) ([]byte, error)` (a baseline JPEG, quality 88, of `OutSize`).

- [ ] **Step 1: Failing test** `TestOutSizeIsPlexs` with the four rows of the Global Constraints' size line, plus: a 200 x 300 source in a 360 x 360 cover box is 200 x 300; a box with a zero side returns `0, 0`. `TestScaledIsAJPEGOfThatSize`: a 500 x 735 gradient scaled into 360 x 360 cover decodes as 360 x 529.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement. The factor is `max(boxW/srcW, boxH/srcH)` for cover and `min` for fit, at most 1; each side is rounded to nearest, at least 1. Scale with `draw.CatmullRom`.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `plexposters: a poster is scaled into the box asked for as Plex scales it -- cover with minSize=1, fit without, never up`.

### Task 4: The pairing list gives the twin's path

**Files:**
- Modify: `pkg/plexposters/pairs.go`
- Test: `pkg/plexposters/pairs_test.go` (create or extend)

**Interfaces:**
- Produces: `(*Pairs).Compact(name string) (path string, ok bool)`. A path is kept only when it begins `/art/` and holds `size=compact`; any other entry is dropped at the read.

- [ ] **Step 1: Failing test** `TestPairsGiveTheTwinsPath`: an `httptest` server answers `{"posters":[{"url":"https://c.example/art/movie/u/poster?v=abc","compact":"/art/movie/u/poster?size=compact&v=def"},{"url":"https://c.example/x","compact":"https://evil.example/y"}]}`; after `Refresh`, `Compact(sha1hex(url1))` is the path and true; the second is false.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `plexposters: the pairing list gives a twin's path, and keeps only a path under /art`.

### Task 5: Would Plex serve this client

**Files:**
- Create: `pkg/plexposters/access.go`
- Test: `pkg/plexposters/access_test.go`

**Interfaces:**
- Produces:
  ```go
  // Access asks Plex whether a client may see an item, and remembers the
  // answer per token and library.
  type Access struct {
      Target string        // Plex, host:port
      HTTP   *http.Client  // nil: as pkg/plexhubs builds its own
      Now    func() time.Time
  }
  func (a *Access) Allowed(ctx context.Context, from *http.Request, section, item int64) bool
  ```
- `Allowed` reads the token from `from`'s `X-Plex-Token` header, else its query; none is false. It asks `GET /library/metadata/<item>` on `Target` (https when `from.TLS != nil`, `Host` as `from.Host`), with `X-Plex-Token` as a header, `Accept: application/json`, `X-Plex-Container-Start: 0`, `X-Plex-Container-Size: 0`; the body is discarded through a 64 KiB cap. `200` is yes, kept 10 minutes; any other status is no, kept 1 minute; a transport error is no, not kept. The key is `sha256(token)` and `section`. At 4096 entries the map is emptied.

- [ ] **Step 1: Failing tests** against an `httptest` Plex that answers 200 for token `owner` and 401 for `guest`, counting calls: owner allowed, a second item of the same section costs no call; guest refused, and refused again without a call inside a minute; no token refused with no call; the token in the query works; after `Now` moves 11 minutes the owner is asked again; the request Plex received carried the token as a header and no token in its URL.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `plexposters: Plex is asked whether a client may see an item, once per token and library for ten minutes`.

### Task 6: The twin's bytes, scaled, at hand

**Files:**
- Create: `pkg/plexposters/twins.go`
- Test: `pkg/plexposters/twins_test.go`

**Interfaces:**
- Consumes: `Scaled` (Task 3).
- Produces:
  ```go
  // Twins fetches compact posters from clustarr and keeps the scaled answers.
  type Twins struct {
      URL      string       // clustarr UI's URL
      HTTP     *http.Client
      MaxBytes int          // of kept answers; 0 is 64 MiB
  }
  func (t *Twins) Answer(ctx context.Context, path string, boxW, boxH int, cover bool) ([]byte, bool)
  ```
- The key is `path` (it carries the twin's digest), the box and `cover`. A miss fetches `URL + path` (status 200 and `Content-Type: image/jpeg`, read through a 4 MiB cap), decodes and scales. Callers asking for the same key while one works wait for that one result (and stop waiting when their own `ctx` ends). Kept answers are evicted least-recently-used past `MaxBytes`. Anything else is `nil, false`.

- [ ] **Step 1: Failing tests** with an `httptest` clustarr serving a real 500 x 750 JPEG: an answer decodes as 360 x 540; 70 goroutines asking for the same key make one fetch; a second size of the same path makes a second fetch and both are kept; a 404, a `text/html` body, an undecodable body and a body over the cap are each `false`; with `MaxBytes` just over one answer the first key is fetched again after a second key was asked; a caller whose context ends while another works returns `false` at once and the worker's result is still kept.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run with `-race`. Expected: PASS.
- [ ] **Step 5:** Commit `plexposters: a compact poster is fetched from clustarr once, scaled once per size asked, and kept within a byte bound`.

### Task 7: The server

**Files:**
- Create: `pkg/plexposters/serve.go`
- Modify: `pkg/plexposters/metrics.go`
- Test: `pkg/plexposters/serve_test.go`

**Interfaces:**
- Consumes: Tasks 1 to 6.
- Produces:
  ```go
  // Row is what a row says of its poster: user_thumb_url and its library.
  type Row func(ctx context.Context, id int64) (thumb string, section int64, err error)

  type Server struct {
      Observer *Observer   // still offered every request; may be nil
      Rules    []Rule
      Row      Row
      Pairs    *Pairs
      Access   *Access
      Twins    *Twins
      Metrics  *Metrics
      Logger   *slog.Logger
      Budget   time.Duration // 0 is 1500 ms
  }
  func (s *Server) Divert(ctx context.Context, req *http.Request) (*http.Response, bool)
  ```
- New counter `clusterplex_poster_answers_total{result}`, `result` one of: `served`, `not-poster`, `params`, `format`, `size`, `large`, `row`, `unpaired`, `no-token`, `denied`, `bytes`, `time`. Requests that are not to the photo transcoder are not counted.
- Order of checks, each naming its decline: not a poster target (`not-poster`); `!Understood` (`params`); format other than empty or `jpeg` (`format`); width or height not positive, or `upscale` set to anything but empty, `0` or `1` (`size`); `!Small` (`large`); the row cannot be read, or its thumb is not `metadata://posters/..._<sha1>` (`row`); no twin (`unpaired`); no token (`no-token`); `!Allowed` (`denied`); no bytes (`bytes`); the budget ran out at any step (`time`).
- The budget is 1500 ms, not the design's "a few hundred milliseconds": a decline for time leaves the regular poster in the phone's cache for three days beside compact neighbours, and Plex itself takes longer than that on a cold grid. Record this as a ruling in the ledger.
- The response: `StatusCode 200`, `ProtoMajor/Minor 1.1`, the Global Constraints' headers, `ContentLength` set, the body the bytes.

- [ ] **Step 1: Failing tests.** `TestTheServerAnswersAsPlexDoes`: fakes for all five parts (a real `Pairs` fed by `httptest`, a real `Twins`, a real `Access`); the phone's grid request with `X-Plex-Token: owner` is claimed; status, the four headers and no `ETag`/`Last-Modified`; the body decodes as 360 x 540 from a 500 x 750 twin; `minSize=0` gives 240 x 360. `TestTheServerDeclines`: one row per `result` above, each built by changing exactly one thing from the served case, asserting `claimed == false` and the counter's label; among them the Review Focus case, where the row's thumb names a SHA-1 the list no longer holds. `TestTheServerStillFeedsTheObserver`: a served and a declined request each reach the observer's queue. `TestAGridsBurstIsAllServed`: 70 distinct posters asked at once against a clustarr that takes 20 ms each are all served.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the package with `-race`. Expected: PASS.
- [ ] **Step 5:** Falsify: make `Allowed` always true, watch the `denied` row fail, revert.
- [ ] **Step 6:** Commit `plexposters: serve -- a small poster request is answered with clustarr's compact rendition, scaled and headed as Plex answers it; every doubt declines`.

### Task 8: The manager serves

**Files:**
- Modify: `cmd/manager/posters.go`, `docs/configuration.md`
- Test: `cmd/manager/posters_test.go`, `pkg/proxy/divert_test.go` (one case)

**Interfaces:**
- Consumes: `Server` (Task 7); `m.pool`; `m.Config.Clustarr.UIURL`; Plex's address as `onNowDiverter` is given it.

- [ ] **Step 1: Failing tests.** `TestPostersDiverterByMode`, on a `Manager` built as `main` builds it: `off` is nil; `observe` claims nothing; `serve` with no `Clustarr.UIURL` logs one warning and observes. In `pkg/proxy`: a `Divert` that returns the Task 7 response reaches a client of the real proxy with status, headers and body intact, over plain HTTP and over the proxy's TLS.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement: the row query becomes `SELECT COALESCE(user_thumb_url, ''), COALESCE(library_section_id, 0) FROM metadata_items WHERE id = $1`; the "serve is not built" warning goes; the start line says `mode` and the rules.
- [ ] **Step 4:** Run `go test ./cmd/manager/ ./pkg/proxy/ ./pkg/plexposters/` and `go vet ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `manager: plex.compactPosters.mode serve builds the poster server`.

### Task 9: Proven against a real Plex, then talos

- [ ] **Step 1:** On the rig (never talos first: a manager that panics takes Plex down), run the image with `mode: serve` against a clustarr that has compact posters. With the owner's token and with a shared user's: `curl` the phone's grid request through the manager's port for a paired item, a season, an item the shared user cannot see, and an unpaired item. Expected: compact bytes (their digest is the scaled twin's, not Plex's), then Plex's own answer for the other three; `clusterplex_poster_answers_total` shows `served`, `unpaired`, `denied`, `unpaired`.
- [ ] **Step 2:** Watch the manager through its first ten-minute pass and its memory with a 500-poster grid asked twice.
- [ ] **Step 3:** talos, at the owner's word and announced: the image tag in the proxy's values on the deployed chart, and the mode and rules as hand-set lines in ConfigMap `plex-config` before the restart, as `observe` was (a chart version change restarts every clustarr pod: charts cluster-plex 0.6.14 and clustarr 0.6.21 are published and wait for a roll that restarts them anyway). Watch the first ten-minute pass before calling it up. The owner's phone keeps each regular poster for up to three days under its URL: the comparison needs the app's image cache cleared (or the app reinstalled) first.
- [ ] **Step 4:** Record in `docs/` here and in clustarr's `docs/claude/status.md`.
