package clustarrlib

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/mediactl/clusterplex/pkg/clustarrobj"
)

// clustarrLibrary is the sibling checkout's pkg/library: the contract's
// views (contract/v1.sql) and the tables they read (schemas/ddl), which
// clustarr's store makes. The test reads them as clustarr ships them.
var clustarrLibrary = filepath.Join("..", "..", "..", "clustarr", "pkg", "library")

// contractDB is a fresh database holding clustarr's MediaFile and Episode
// tables, the feed's head and change, and library_v1.
func contractDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("CLUSTERPLEX_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CLUSTERPLEX_TEST_POSTGRES_DSN is not set")
	}
	if _, err := os.Stat(filepath.Join(clustarrLibrary, "contract", "v1.sql")); err != nil {
		t.Skipf("no clustarr checkout beside this one: %v", err)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "contract_" + hex.EncodeToString(b[:])
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	exec := func(sql string) {
		t.Helper()
		_, err := pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	exec(`CREATE SCHEMA library;
CREATE TABLE library.head (kind text PRIMARY KEY, seq bigint NOT NULL DEFAULT 0, floor bigint NOT NULL DEFAULT 0);
CREATE TABLE library.change (kind text NOT NULL, seq bigint NOT NULL, namespace text NOT NULL, name text NOT NULL, uid uuid NOT NULL,
	op "char" NOT NULL, at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY (kind, seq));`)
	for _, f := range []string{"schemas/ddl/mediafile.sql", "schemas/ddl/episode.sql", "contract/v1.sql"} {
		raw, err := os.ReadFile(filepath.Join(clustarrLibrary, f))
		require.NoError(t, err)
		exec(string(raw))
	}
	return pool
}

func uidOf(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

// insertFile writes a MediaFile's rows as clustarr's native storage holds
// them: a full one with every list, or (sparse) a path alone.
func insertFile(t *testing.T, pool *pgxpool.Pool, i int, version int64, full bool, deleted int64) {
	t.Helper()
	ctx := context.Background()
	uid := uidOf(i)
	var del any
	if deleted > 0 {
		del = deleted
	}
	if !full {
		_, err := pool.Exec(ctx, `INSERT INTO library.mediafile (uid, namespace, name, version, creation_timestamp, deleted_seq, spec, spec_path, spec_size_bytes)
			VALUES ($1, 'media', $2, $3, '2026-11-01T00:00:00Z', $4, true, $5, 7)`, uid, fmt.Sprint("f-", i), version, del, fmt.Sprintf("/data/m/%d.mkv", i))
		require.NoError(t, err)
		return
	}
	_, err := pool.Exec(ctx, `INSERT INTO library.mediafile (uid, namespace, name, version, creation_timestamp, deleted_seq,
		spec, spec_path, spec_size_bytes, spec_mod_time, spec_edition, spec_media_ref, spec_media_ref_kind, spec_media_ref_name, spec_media_ref_keys,
		status, status_probe_hash, status_media_info, status_media_info_container, status_media_info_video_codec, status_media_info_width,
		status_media_info_height, status_media_info_runtime_millis, status_media_info_hdr, status_media_info_dovi_profile,
		status_markers, status_markers_result, status_markers_analysis, status_markers_analysis_result)
		VALUES ($1, 'media', $2, $3, '2026-11-01T00:00:00Z', $4, true, $5, 42, '2026-11-02T03:04:05Z', 'Director''s Cut', true, 'episode', 'show',
		ARRAY['s01e01','s01e02'], true, 'p1', true, 'matroska', 'hevc', 3840, 2160, 7200000, 'HDR10', 8, true, 'Found', true, 'Done')`,
		uid, fmt.Sprint("f-", i), version, del, fmt.Sprintf("/data/m/%d.mkv", i))
	require.NoError(t, err)
	for _, stmt := range []string{
		`INSERT INTO library.mediafile__status_media_info_audio (uid, ord, "index", codec, language, channels, "default", sample_rate_hz) VALUES ($1, 0, 1, 'eac3', 'en', 6, true, 48000), ($1, 1, 2, 'aac', 'ja', 2, false, 48000)`,
		`INSERT INTO library.mediafile__status_media_info_subtitles (uid, ord, "index", codec, language, forced) VALUES ($1, 0, 3, 'subrip', 'en', true)`,
		`INSERT INTO library.mediafile__status_markers_segments (uid, ord, kind, start_ms, end_ms, source, confidence) VALUES ($1, 0, 'intro', 1000, 61000, 'detected', 90)`,
		`INSERT INTO library.mediafile__status_sidecars (uid, ord, name, language, hi) VALUES ($1, 0, 'a.en.srt', 'en', true)`,
	} {
		_, err := pool.Exec(ctx, stmt, uid)
		require.NoError(t, err)
	}
}

// fullFile is the full file as clustarr's JSON tables hold it: the same
// values, with a field the contract does not carry.
func fullFile(i int) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "MediaFile",
		"metadata": map[string]any{"name": fmt.Sprint("f-", i), "namespace": "media", "uid": uidOf(i)},
		"spec": map[string]any{"path": fmt.Sprintf("/data/m/%d.mkv", i), "sizeBytes": int64(42), "modTime": "2026-11-02T03:04:05Z",
			"edition": "Director's Cut", "mediaRef": map[string]any{"kind": "episode", "name": "show", "keys": []any{"s01e01", "s01e02"}}},
		"status": map[string]any{"probeHash": "p1",
			"mediaInfo": map[string]any{"container": "matroska", "videoCodec": "hevc", "width": int64(3840), "height": int64(2160),
				"runtimeMillis": int64(7200000), "hdr": "HDR10", "doviProfile": int64(8),
				"audio": []any{
					map[string]any{"index": int64(1), "codec": "eac3", "language": "en", "channels": int64(6), "default": true, "sampleRateHz": int64(48000)},
					map[string]any{"index": int64(2), "codec": "aac", "language": "ja", "channels": int64(2), "default": false, "sampleRateHz": int64(48000)},
				},
				"subtitles": []any{map[string]any{"index": int64(3), "codec": "subrip", "language": "en", "forced": true}}},
			"markers": map[string]any{"result": "Found", "analysis": map[string]any{"result": "Done"},
				"segments": []any{map[string]any{"kind": "intro", "startMs": int64(1000), "endMs": int64(61000), "source": "detected", "confidence": int64(90)}}},
			"sidecars": []any{map[string]any{"name": "a.en.srt", "language": "en", "hi": true}}},
	}}
}

func setHead(t *testing.T, pool *pgxpool.Pool, kind string, seq, floor int64) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO library.head (kind, seq, floor) VALUES ($1, $2, $3)
		ON CONFLICT (kind) DO UPDATE SET seq = $2, floor = $3`, kind, seq, floor)
	require.NoError(t, err)
}

func addChange(t *testing.T, pool *pgxpool.Pool, seq int64, i int, op string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO library.change (kind, seq, namespace, name, uid, op) VALUES ('MediaFile', $1, 'media', $2, $3, $4)`,
		seq, fmt.Sprint("f-", i), uidOf(i), op)
	require.NoError(t, err)
}

// TestTheContractListIsTheObjects: a list through library_v1 -- more files
// than a cursor's page, with every list a file holds -- gives each file
// whole, its children its own, a gone file left out, at the head's
// version; and a full file's seed key is the v2 form, equal to the key the
// same file read from the JSON tables has.
func TestTheContractListIsTheObjects(t *testing.T) {
	pool := contractDB(t)
	const n = contractPage*2 + 7
	for i := range n {
		insertFile(t, pool, i, int64(i+1), i%2 == 0, 0)
	}
	insertFile(t, pool, n, int64(n+1), true, int64(n+2))
	setHead(t, pool, "MediaFile", int64(n+2), 0)
	src := &Source{Pool: pool, Kind: "MediaFile", Table: "mediafile", Contract: true}
	got, err := src.List(metav1.ListOptions{})
	require.NoError(t, err)
	list := got.(*unstructured.UnstructuredList)
	assert.Equal(t, fmt.Sprint(n+2), list.GetResourceVersion())
	require.Len(t, list.Items, n, "every live file, the gone one left out")
	for i, u := range list.Items {
		assert.Equal(t, uidOf(i), string(u.GetUID()), "uid order")
		audio, _, _ := unstructured.NestedSlice(u.Object, "status", "mediaInfo", "audio")
		sidecars, _, _ := unstructured.NestedSlice(u.Object, "status", "sidecars")
		if i%2 == 0 {
			require.Len(t, audio, 2, "file %d's own audio", i)
			require.Len(t, sidecars, 1)
		} else {
			assert.Empty(t, audio)
			_, has, _ := unstructured.NestedMap(u.Object, "status")
			assert.False(t, has, "a sparse file has no status")
		}
	}
	o := clustarrobj.Of(&list.Items[0])
	assert.Contains(t, o.SeedKey, "v2:")
	assert.Equal(t, clustarrobj.SeedKeyV2(clustarrobj.Of(fullFile(0))), o.SeedKey, "the key the bridge stamps")
	assert.Equal(t, []string{"s01e01", "s01e02"}, o.MediaKeys)
	assert.Equal(t, "2026-11-02T03:04:05Z", o.ModTime)
	assert.Equal(t, "Director's Cut", o.Edition)
}

// TestTheContractFeedTellsEachChange: a created file is an A, a changed one
// an M, a deleted one a D read from its gone row with its children; a file
// changed again beyond the window waits for the read that reaches it; a
// cursor below the floor is expired.
func TestTheContractFeedTellsEachChange(t *testing.T) {
	pool := contractDB(t)
	insertFile(t, pool, 1, 1, true, 0)  // A at 1
	insertFile(t, pool, 2, 3, false, 0) // A at 2, M at 3
	insertFile(t, pool, 3, 5, true, 5)  // A at 4, D at 5
	insertFile(t, pool, 4, 7, false, 0) // A at 6, M at 7 (beyond a window of 6)
	for _, c := range []struct {
		seq int64
		i   int
		op  string
	}{{1, 1, "A"}, {2, 2, "A"}, {3, 2, "M"}, {4, 3, "A"}, {5, 3, "D"}, {6, 4, "A"}, {7, 4, "M"}} {
		addChange(t, pool, c.seq, c.i, c.op)
	}
	setHead(t, pool, "MediaFile", 7, 0)
	src := &Source{Pool: pool, Kind: "MediaFile", Table: "mediafile", Contract: true}
	changes, next, err := src.contractChanges(context.Background(), 0)
	require.NoError(t, err)
	assert.Equal(t, int64(7), next)
	var got []string
	for _, c := range changes {
		got = append(got, fmt.Sprintf("%s %s@%d", c.typ, c.obj.GetName(), c.version))
	}
	assert.Equal(t, []string{"ADDED f-1@1", "MODIFIED f-2@3", "DELETED f-3@5", "MODIFIED f-4@7"}, got)
	sidecars, _, _ := unstructured.NestedSlice(changes[2].obj.Object, "status", "sidecars")
	assert.Len(t, sidecars, 1, "a deleted file's children read by its uid")

	t.Log("a window that ends before f-4's last change leaves it for the next read")
	_, err = pool.Exec(context.Background(), `UPDATE library.mediafile SET version = 1007 WHERE uid = $1`, uidOf(4))
	require.NoError(t, err)
	changes, _, err = src.contractChanges(context.Background(), 0)
	require.NoError(t, err)
	for _, c := range changes {
		assert.NotEqual(t, "f-4", c.obj.GetName(), "changed again beyond the window")
	}

	setHead(t, pool, "MediaFile", 7, 3)
	_, _, err = src.contractChanges(context.Background(), 2)
	require.Error(t, err, "a cursor below the floor")
}

// TestTheContractWatchSendsItsInitialEvents: a streamed list sends every
// live file as Added, then the bookmark at the head, then follows the feed.
func TestTheContractWatchSendsItsInitialEvents(t *testing.T) {
	pool := contractDB(t)
	insertFile(t, pool, 1, 1, true, 0)
	insertFile(t, pool, 2, 2, false, 0)
	addChange(t, pool, 1, 1, "A")
	addChange(t, pool, 2, 2, "A")
	setHead(t, pool, "MediaFile", 2, 0)
	src := &Source{Pool: pool, Kind: "MediaFile", Table: "mediafile", Contract: true, Poll: 100 * time.Millisecond}
	yes := true
	w, err := src.Watch(metav1.ListOptions{SendInitialEvents: &yes})
	require.NoError(t, err)
	defer w.Stop()
	next := func() watch.Event {
		select {
		case e := <-w.ResultChan():
			return e
		case <-time.After(10 * time.Second):
			t.Fatal("no event")
			return watch.Event{}
		}
	}
	assert.Equal(t, watch.Added, next().Type)
	assert.Equal(t, watch.Added, next().Type)
	mark := next()
	require.Equal(t, watch.Bookmark, mark.Type)
	assert.Equal(t, "2", mark.Object.(*unstructured.Unstructured).GetResourceVersion())

	insertFile(t, pool, 3, 3, false, 0)
	addChange(t, pool, 3, 3, "A")
	setHead(t, pool, "MediaFile", 3, 0)
	e := next()
	assert.Equal(t, watch.Added, e.Type)
	assert.Equal(t, "f-3", e.Object.(*unstructured.Unstructured).GetName())
}

// TestTwoKindsShareTwoConnections: on a pool of two connections -- what a
// process holds under the contract's role -- the kinds' watches share one
// LISTEN and one connection for reads, and each is woken by its kind's
// notification (the poll is too slow to be what wakes it).
func TestTwoKindsShareTwoConnections(t *testing.T) {
	base := contractDB(t)
	cfg := base.Config().Copy()
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	notifier := NewNotifier(ctx, pool)
	setHead(t, base, "MediaFile", 0, 0)
	setHead(t, base, "Episode", 0, 0)
	follow := func(kind, table string) watch.Interface {
		src := &Source{Pool: pool, Kind: kind, Table: table, Contract: true, Notifier: notifier, Poll: time.Hour}
		yes := true
		w, err := src.Watch(metav1.ListOptions{SendInitialEvents: &yes})
		require.NoError(t, err)
		e := <-w.ResultChan()
		require.Equal(t, watch.Bookmark, e.Type, kind)
		return w
	}
	files, episodes := follow("MediaFile", "mediafile"), follow("Episode", "episode")
	defer files.Stop()
	defer episodes.Stop()
	// A subscription and the notifier's connect each wake every watch
	// once; let those reads pass, so only a notification wakes what follows.
	time.Sleep(time.Second)

	insertFile(t, base, 1, 1, false, 0)
	addChange(t, base, 1, 1, "A")
	setHead(t, base, "MediaFile", 1, 0)
	_, err = base.Exec(context.Background(), `INSERT INTO library.episode (uid, namespace, name, version, spec, spec_series_ref) VALUES ($1, 'media', 'e-1', 1, true, 's')`, uidOf(50))
	require.NoError(t, err)
	_, err = base.Exec(context.Background(), `INSERT INTO library.change (kind, seq, namespace, name, uid, op) VALUES ('Episode', 1, 'media', 'e-1', $1, 'A')`, uidOf(50))
	require.NoError(t, err)
	setHead(t, base, "Episode", 1, 0)
	_, err = base.Exec(context.Background(), `SELECT pg_notify('library', 'MediaFile'), pg_notify('library', 'Episode')`)
	require.NoError(t, err)
	for _, w := range []watch.Interface{files, episodes} {
		select {
		case e := <-w.ResultChan():
			assert.Equal(t, watch.Added, e.Type)
		case <-time.After(10 * time.Second):
			t.Fatal("a kind was not woken")
		}
	}
	assert.LessOrEqual(t, pool.Stat().TotalConns(), int32(2))
}

// TestBothReadersGiveTheSameObject: a file and an episode read through
// library_v1 and read from the JSON tables -- full, with fields the
// contract does not carry, and sparse -- become the same clustarrobj.Object
// in every field cluster-plex reads after Of(): the probe, markers and
// sidecars as the seeder decodes them (SeedInput), the seed key the v2 key
// of the JSON read.
// readerTwins writes a full and a sparse file and episode as clustarr's
// native storage holds them, and answers their JSON twins by name: the same
// objects as the JSON tables hold them, the full ones with fields the
// contract does not carry.
func readerTwins(t *testing.T, pool *pgxpool.Pool) map[string]*unstructured.Unstructured {
	t.Helper()
	ctx := context.Background()
	insertFile(t, pool, 0, 1, true, 0)
	insertFile(t, pool, 1, 2, false, 0)
	_, err := pool.Exec(ctx, `INSERT INTO library.episode (uid, namespace, name, version, creation_timestamp, spec, spec_series_ref, spec_season_number, spec_episode_number,
		status, status_plex_id, status_title, status_overview, status_air_date, status_phase)
		VALUES ($1, 'media', 'e-full', 3, '2026-11-01T00:00:00Z', true, 'show', 1, 2, true, '4242', 'Pilot', 'It begins.', '2026-01-02T00:00:00Z', 'Imported'),
		       ($2, 'media', 'e-sparse', 4, '2026-11-01T00:00:00Z', true, 'show', 1, 3, NULL, NULL, NULL, NULL, NULL, NULL)`, uidOf(10), uidOf(11))
	require.NoError(t, err)
	setHead(t, pool, "MediaFile", 2, 0)
	setHead(t, pool, "Episode", 4, 0)

	meta := func(name, uid string, version int) map[string]any {
		return map[string]any{"name": name, "namespace": "media", "uid": uid, "resourceVersion": fmt.Sprint(version), "creationTimestamp": "2026-11-01T00:00:00Z"}
	}
	full := fullFile(0)
	full.Object["metadata"] = meta("f-0", uidOf(0), 1)
	twins := map[string]*unstructured.Unstructured{
		"f-0": full,
		"f-1": {Object: map[string]any{"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "MediaFile", "metadata": meta("f-1", uidOf(1), 2),
			"spec": map[string]any{"path": "/data/m/1.mkv", "sizeBytes": int64(7)}}},
		"e-full": {Object: map[string]any{"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "Episode", "metadata": meta("e-full", uidOf(10), 3),
			"spec":   map[string]any{"seriesRef": "show", "seasonNumber": int64(1), "episodeNumber": int64(2), "monitored": true},
			"status": map[string]any{"plexID": "4242", "title": "Pilot", "overview": "It begins.", "airDate": "2026-01-02T00:00:00Z", "phase": "Imported"}}},
		"e-sparse": {Object: map[string]any{"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "Episode", "metadata": meta("e-sparse", uidOf(11), 4),
			"spec": map[string]any{"seriesRef": "show", "seasonNumber": int64(1), "episodeNumber": int64(3)}}},
	}
	return twins
}

func TestBothReadersGiveTheSameObject(t *testing.T) {
	pool := contractDB(t)
	twins := readerTwins(t, pool)
	read := map[string]*unstructured.Unstructured{}
	for _, src := range []*Source{
		{Pool: pool, Kind: "MediaFile", Table: "mediafile", Contract: true},
		{Pool: pool, Kind: "Episode", Table: "episode", Contract: true},
	} {
		got, err := src.List(metav1.ListOptions{})
		require.NoError(t, err)
		for _, u := range got.(*unstructured.UnstructuredList).Items {
			read[u.GetName()] = u.DeepCopy()
		}
	}
	require.Len(t, read, len(twins))
	for name, twin := range twins {
		fromContract, fromJSON := clustarrobj.Of(read[name]), clustarrobj.Of(twin)
		if twin.GetKind() == "MediaFile" {
			assert.Equal(t, clustarrobj.SeedKeyV2(fromJSON), fromContract.SeedKey, "%s: the seed key", name)
			inC, okC := fromContract.SeedInput()
			inJ, okJ := fromJSON.SeedInput()
			assert.Equal(t, okJ, okC, name)
			assert.Equal(t, inJ, inC, "%s: what the seeder reads", name)
		}
		for _, o := range []*clustarrobj.Object{fromContract, fromJSON} {
			o.SeedKey, o.Probe, o.Markers, o.Sidecars = "", nil, nil, nil
		}
		assert.Equal(t, fromJSON, fromContract, "%s: every other field", name)
	}
}

// TestVerifyHoldsTheReadersToEachOther: the cutover's check finds no
// difference between the JSON tables and library_v1 over the same objects,
// and names one by uid and field -- a changed edition, a row missing from
// either side.
func TestVerifyHoldsTheReadersToEachOther(t *testing.T) {
	pool := contractDB(t)
	ctx := context.Background()
	twins := readerTwins(t, pool)
	_, err := pool.Exec(ctx, `CREATE SCHEMA library_json;
CREATE TABLE library_json.head (kind text PRIMARY KEY, seq bigint NOT NULL DEFAULT 0, floor bigint NOT NULL DEFAULT 0);
CREATE TABLE library_json.mediafile (namespace text, name text, version bigint, body jsonb, status jsonb, managed jsonb, PRIMARY KEY (namespace, name));
CREATE TABLE library_json.episode (namespace text, name text, version bigint, body jsonb, status jsonb, managed jsonb, PRIMARY KEY (namespace, name));
INSERT INTO library_json.head VALUES ('MediaFile', 2, 0), ('Episode', 4, 0);`)
	require.NoError(t, err)
	for _, u := range twins {
		body := u.DeepCopy()
		status := body.Object["status"]
		delete(body.Object, "status")
		rawBody, err := json.Marshal(body.Object)
		require.NoError(t, err)
		var rawStatus any
		if status != nil {
			b, err := json.Marshal(status)
			require.NoError(t, err)
			rawStatus = string(b)
		}
		_, err = pool.Exec(ctx, `INSERT INTO library_json.`+map[string]string{"MediaFile": "mediafile", "Episode": "episode"}[u.GetKind()]+
			` (namespace, name, version, body, status, managed) VALUES ('media', $1, $2, $3::jsonb, $4::jsonb, '[]')`,
			u.GetName(), u.GetResourceVersion(), string(rawBody), rawStatus)
		require.NoError(t, err)
	}
	diffs, err := Verify(ctx, pool, pool, "library_json", "")
	require.NoError(t, err)
	assert.Empty(t, diffs)

	_, err = pool.Exec(ctx, `UPDATE library_json.mediafile SET body = jsonb_set(body, '{spec,edition}', '"Theatrical"') WHERE name = 'f-0'`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM library_json.episode WHERE name = 'e-sparse'`)
	require.NoError(t, err)
	diffs, err = Verify(ctx, pool, pool, "library_json", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"Episode " + uidOf(11) + " missing from the JSON tables", "MediaFile " + uidOf(0) + " Edition"}, diffs)
}
