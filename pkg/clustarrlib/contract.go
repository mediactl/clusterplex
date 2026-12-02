package clustarrlib

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/mediactl/clusterplex/pkg/clustarrobj"
)

// The library_v1 contract (clustarr's pkg/library/contract/v1.sql, its
// native-columns design, section 4): views and nothing else, read with the
// contract's role. A Source with Contract set reads them in place of the
// JSON tables:
//
//	library_v1.mediafile, mediafile_gone   one row a file; _gone holds the deleted ones still in the feed's window
//	library_v1.mediafile_{key,audio,subtitle,segment,sidecar}   its lists, by (uid, ord), a gone file's too
//	library_v1.episode, episode_gone
//	library_v1.head (kind, seq, floor), library_v1.change (kind, seq, namespace, name, uid, op)
//
// It builds the same objects the JSON tables give, from the contract's
// columns, marked (clustarrobj.ContractAnnotation) so their seed key is the
// v2 form.

// contractPage is how many rows a list fetches from a cursor at a time.
const contractPage = 500

// view is one kind's contract views and how a row becomes an object.
type view struct {
	live, gone string
	cols       string
	children   []child
	scan       func(pgx.Rows, bool) (*row, error)
}

// row is a parent row: the object it starts, its uid and version, and the
// delete's sequence for a gone row.
type row struct {
	uid     string
	version int64
	deleted int64
	obj     *unstructured.Unstructured
}

// child is a list's view: its columns after (uid, ord), and how an item
// lands in its object.
type child struct {
	view, cols string
	scan       func(pgx.Rows) (uid string, item any, err error)
	attach     func(obj *unstructured.Unstructured, items []any)
}

func (s *Source) contractView() (*view, error) {
	switch s.Kind {
	case "MediaFile":
		return mediaFileView, nil
	case "Episode":
		return episodeView, nil
	}
	return nil, fmt.Errorf("clustarrlib: library_v1 has no %s", s.Kind)
}

// put sets path to v when v is not nil (a NULL column is an absent field).
func put(obj map[string]any, v any, path ...string) {
	switch x := v.(type) {
	case nil:
		return
	case *string:
		if x == nil {
			return
		}
		v = *x
	case *int64:
		if x == nil {
			return
		}
		v = *x
	case *bool:
		if x == nil {
			return
		}
		v = *x
	case *time.Time:
		if x == nil {
			return
		}
		v = x.UTC().Format(time.RFC3339Nano)
	}
	_ = unstructured.SetNestedField(obj, v, path...)
}

func newObject(kind, namespace, name, uid string, version int64, created *time.Time) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": kind}}
	u.SetNamespace(namespace)
	u.SetName(name)
	u.SetUID(types.UID(uid))
	u.SetResourceVersion(strconv.FormatInt(version, 10))
	if created != nil {
		put(u.Object, created, "metadata", "creationTimestamp")
	}
	u.SetAnnotations(map[string]string{clustarrobj.ContractAnnotation: clustarrobj.ContractV1})
	return u
}

var mediaFileView = &view{
	live: "library_v1.mediafile", gone: "library_v1.mediafile_gone",
	cols: `namespace, name, uid::text, version, created_at, path, media_kind, media_name, size_bytes, mod_time, edition, probe_hash,
media_info, container, video_codec, video_profile, pixel_format, video_bit_depth, width, height, fps_milli, video_bitrate_kbps,
runtime_millis, hdr, markers, markers_result, markers_analysis_result`,
	scan: func(rows pgx.Rows, gone bool) (*row, error) {
		var (
			ns, name, uid                                                         string
			version                                                               int64
			created, modTime                                                      *time.Time
			path, kind, mediaName, edition, probeHash                             *string
			size, bitDepth, width, height, fps, bitrate, runtime, deleted         *int64
			mediaInfo, markers                                                    bool
			container, codec, profile, pixFmt, hdr, markersResult, analysisResult *string
		)
		dest := []any{&ns, &name, &uid, &version, &created, &path, &kind, &mediaName, &size, &modTime, &edition, &probeHash,
			&mediaInfo, &container, &codec, &profile, &pixFmt, &bitDepth, &width, &height, &fps, &bitrate, &runtime, &hdr,
			&markers, &markersResult, &analysisResult}
		if gone {
			dest = append(dest, &deleted)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		u := newObject("MediaFile", ns, name, uid, version, created)
		o := u.Object
		put(o, path, "spec", "path")
		put(o, kind, "spec", "mediaRef", "kind")
		put(o, mediaName, "spec", "mediaRef", "name")
		put(o, size, "spec", "sizeBytes")
		put(o, modTime, "spec", "modTime")
		put(o, edition, "spec", "edition")
		put(o, probeHash, "status", "probeHash")
		if mediaInfo {
			_ = unstructured.SetNestedField(o, map[string]any{}, "status", "mediaInfo")
			for _, f := range []struct {
				v    any
				name string
			}{{container, "container"}, {codec, "videoCodec"}, {profile, "videoProfile"}, {pixFmt, "pixelFormat"},
				{bitDepth, "videoBitDepth"}, {width, "width"}, {height, "height"}, {fps, "fpsMilli"},
				{bitrate, "videoBitrateKbps"}, {runtime, "runtimeMillis"}, {hdr, "hdr"}} {
				put(o, f.v, "status", "mediaInfo", f.name)
			}
		}
		if markers {
			_ = unstructured.SetNestedField(o, map[string]any{}, "status", "markers")
			put(o, markersResult, "status", "markers", "result")
			if analysisResult != nil {
				put(o, analysisResult, "status", "markers", "analysis", "result")
			}
		}
		r := &row{uid: uid, version: version, obj: u}
		if deleted != nil {
			r.deleted = *deleted
		}
		return r, nil
	},
	children: []child{
		{view: "library_v1.mediafile_key", cols: "key",
			scan: func(rows pgx.Rows) (string, any, error) {
				var uid string
				var ord int32
				var key *string
				err := rows.Scan(&uid, &ord, &key)
				if key == nil {
					return uid, nil, err
				}
				return uid, *key, err
			},
			attach: func(u *unstructured.Unstructured, items []any) {
				_ = unstructured.SetNestedSlice(u.Object, items, "spec", "mediaRef", "keys")
			}},
		{view: "library_v1.mediafile_audio", cols: `"index", codec, profile, language, title, channels, channel_layout, bitrate_kbps, is_default, commentary`,
			scan: func(rows pgx.Rows) (string, any, error) {
				var uid string
				var ord int32
				var index, channels, bitrate *int64
				var codec, profile, language, title, layout *string
				var isDefault, commentary *bool
				err := rows.Scan(&uid, &ord, &index, &codec, &profile, &language, &title, &channels, &layout, &bitrate, &isDefault, &commentary)
				m := map[string]any{}
				put(m, index, "index")
				put(m, codec, "codec")
				put(m, profile, "profile")
				put(m, language, "language")
				put(m, title, "title")
				put(m, channels, "channels")
				put(m, layout, "channelLayout")
				put(m, bitrate, "bitrateKbps")
				put(m, isDefault, "default")
				put(m, commentary, "commentary")
				return uid, m, err
			},
			attach: func(u *unstructured.Unstructured, items []any) {
				if _, ok, _ := unstructured.NestedMap(u.Object, "status", "mediaInfo"); ok {
					_ = unstructured.SetNestedSlice(u.Object, items, "status", "mediaInfo", "audio")
				}
			}},
		{view: "library_v1.mediafile_subtitle", cols: `"index", codec, language, title, forced, hearing_impaired, bitmap`,
			scan: func(rows pgx.Rows) (string, any, error) {
				var uid string
				var ord int32
				var index *int64
				var codec, language, title *string
				var forced, hi, bitmap *bool
				err := rows.Scan(&uid, &ord, &index, &codec, &language, &title, &forced, &hi, &bitmap)
				m := map[string]any{}
				put(m, index, "index")
				put(m, codec, "codec")
				put(m, language, "language")
				put(m, title, "title")
				put(m, forced, "forced")
				put(m, hi, "hearingImpaired")
				put(m, bitmap, "bitmap")
				return uid, m, err
			},
			attach: func(u *unstructured.Unstructured, items []any) {
				if _, ok, _ := unstructured.NestedMap(u.Object, "status", "mediaInfo"); ok {
					_ = unstructured.SetNestedSlice(u.Object, items, "status", "mediaInfo", "subtitles")
				}
			}},
		{view: "library_v1.mediafile_segment", cols: "kind, start_ms, end_ms, source, confidence",
			scan: func(rows pgx.Rows) (string, any, error) {
				var uid string
				var ord int32
				var kind, source *string
				var start, end, confidence *int64
				err := rows.Scan(&uid, &ord, &kind, &start, &end, &source, &confidence)
				m := map[string]any{}
				put(m, kind, "kind")
				put(m, start, "startMs")
				put(m, end, "endMs")
				put(m, source, "source")
				put(m, confidence, "confidence")
				return uid, m, err
			},
			attach: func(u *unstructured.Unstructured, items []any) {
				if _, ok, _ := unstructured.NestedMap(u.Object, "status", "markers"); ok {
					_ = unstructured.SetNestedSlice(u.Object, items, "status", "markers", "segments")
				}
			}},
		{view: "library_v1.mediafile_sidecar", cols: "name, language, forced, hi",
			scan: func(rows pgx.Rows) (string, any, error) {
				var uid string
				var ord int32
				var name, language *string
				var forced, hi *bool
				err := rows.Scan(&uid, &ord, &name, &language, &forced, &hi)
				m := map[string]any{}
				put(m, name, "name")
				put(m, language, "language")
				put(m, forced, "forced")
				put(m, hi, "hi")
				return uid, m, err
			},
			attach: func(u *unstructured.Unstructured, items []any) {
				_ = unstructured.SetNestedSlice(u.Object, items, "status", "sidecars")
			}},
	},
}

var episodeView = &view{
	live: "library_v1.episode", gone: "library_v1.episode_gone",
	cols: `namespace, name, uid::text, version, created_at, series_ref, season_number, episode_number, plex_id, title, overview, air_date`,
	scan: func(rows pgx.Rows, gone bool) (*row, error) {
		var (
			ns, name, uid                      string
			version                            int64
			created, airDate                   *time.Time
			seriesRef, plexID, title, overview *string
			season, episode, deleted           *int64
		)
		dest := []any{&ns, &name, &uid, &version, &created, &seriesRef, &season, &episode, &plexID, &title, &overview, &airDate}
		if gone {
			dest = append(dest, &deleted)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		u := newObject("Episode", ns, name, uid, version, created)
		o := u.Object
		put(o, seriesRef, "spec", "seriesRef")
		put(o, season, "spec", "seasonNumber")
		put(o, episode, "spec", "episodeNumber")
		put(o, plexID, "status", "plexID")
		put(o, title, "status", "title")
		put(o, overview, "status", "overview")
		put(o, airDate, "status", "airDate")
		r := &row{uid: uid, version: version, obj: u}
		if deleted != nil {
			r.deleted = *deleted
		}
		return r, nil
	},
}

// contractList streams the kind as it stands in one repeatable-read
// snapshot: the parent view and each child view by cursor, in uid order,
// merged a page at a time, each object handed to visit whole. It answers
// the head at that snapshot.
func (s *Source) contractList(ctx context.Context, visit func(*unstructured.Unstructured) error) (int64, error) {
	v, err := s.contractView()
	if err != nil {
		return 0, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var head int64
	if err := tx.QueryRow(ctx, `SELECT seq FROM library_v1.head WHERE kind = $1`, s.Kind).Scan(&head); err != nil {
		return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
	}
	where, args := "", []any{}
	if s.Namespace != "" {
		where, args = ` WHERE namespace = $1`, []any{s.Namespace}
	}
	parentName := "cp_" + sanitize(v.live)
	if _, err := tx.Exec(ctx, `DECLARE `+parentName+` NO SCROLL CURSOR FOR SELECT `+v.cols+` FROM `+v.live+where+` ORDER BY uid`, args...); err != nil {
		return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
	}
	type pending struct {
		c    child
		name string
		uid  string
		item any
		has  bool
		done bool
		rows []struct {
			uid  string
			item any
		}
	}
	kids := make([]*pending, len(v.children))
	for i, c := range v.children {
		name := "cp_" + sanitize(c.view)
		q := `SELECT uid::text, ord, ` + c.cols + ` FROM ` + c.view + ` WHERE uid IN (SELECT uid FROM ` + v.live + where + `) ORDER BY uid, ord`
		if _, err := tx.Exec(ctx, `DECLARE `+name+` NO SCROLL CURSOR FOR `+q, args...); err != nil {
			return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
		}
		kids[i] = &pending{c: c, name: name}
	}
	// next is a child cursor's next row, read a page at a time.
	next := func(p *pending) error {
		if len(p.rows) == 0 && !p.done {
			rows, err := tx.Query(ctx, fmt.Sprintf(`FETCH %d FROM %s`, contractPage, p.name))
			if err != nil {
				return err
			}
			for rows.Next() {
				uid, item, err := p.c.scan(rows)
				if err != nil {
					rows.Close()
					return err
				}
				p.rows = append(p.rows, struct {
					uid  string
					item any
				}{uid, item})
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if len(p.rows) == 0 {
				p.done = true // the cursor is spent
			}
		}
		if len(p.rows) == 0 {
			p.has = false
			return nil
		}
		p.uid, p.item, p.has = p.rows[0].uid, p.rows[0].item, true
		p.rows = p.rows[1:]
		return nil
	}
	for _, p := range kids {
		if err := next(p); err != nil {
			return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
		}
	}
	for {
		rows, err := tx.Query(ctx, fmt.Sprintf(`FETCH %d FROM %s`, contractPage, parentName))
		if err != nil {
			return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
		}
		var page []*row
		for rows.Next() {
			r, err := v.scan(rows, false)
			if err != nil {
				rows.Close()
				return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
			}
			page = append(page, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
		}
		if len(page) == 0 {
			return head, nil
		}
		for _, r := range page {
			for _, p := range kids {
				var items []any
				// Rows of a uid before this one belong to no live parent.
				for p.has && p.uid < r.uid {
					if err := next(p); err != nil {
						return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
					}
				}
				for p.has && p.uid == r.uid {
					if p.item != nil {
						items = append(items, p.item)
					}
					if err := next(p); err != nil {
						return 0, fmt.Errorf("clustarrlib: list %s: %w", s.Kind, err)
					}
				}
				if len(items) > 0 {
					p.c.attach(r.obj, items)
				}
			}
			if err := visit(r.obj); err != nil {
				return 0, err
			}
		}
	}
}

// contractChanges is changes over library_v1: in one repeatable-read
// snapshot, the head, each object's last change in the window by uid (a
// delete and the object made again under its name are two objects), and
// the rows of those objects, live and gone, with their children. A change
// whose row stands as it left it is answered (A or M from the live view, D
// from the gone one); one changed again beyond the window is left for the
// read that reaches it.
func (s *Source) contractChanges(ctx context.Context, cursor int64) ([]change, int64, error) {
	v, err := s.contractView()
	if err != nil {
		return nil, 0, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var head, floor int64
	if err := tx.QueryRow(ctx, `SELECT seq, floor FROM library_v1.head WHERE kind = $1`, s.Kind).Scan(&head, &floor); err != nil {
		return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
	}
	if cursor < floor {
		return nil, 0, apierrors.NewResourceExpired(fmt.Sprintf("clustarrlib: the %s feed is trimmed up to %d; %d is too old", s.Kind, floor, cursor))
	}
	next := min(head, cursor+window)
	if next < cursor {
		return nil, 0, apierrors.NewResourceExpired(fmt.Sprintf("clustarrlib: the %s feed is at %d, behind the reader's %d", s.Kind, head, cursor))
	}
	type entry struct {
		seq int64
		uid string
		op  string
	}
	rows, err := tx.Query(ctx, `
SELECT seq, uid::text, op::text FROM (
	SELECT DISTINCT ON (uid) seq, uid, op FROM library_v1.change
	WHERE kind = $1 AND seq > $2 AND seq <= $2 + $3 AND ($4 = '' OR namespace = $4)
	ORDER BY uid, seq DESC
) w ORDER BY seq`, s.Kind, cursor, window, s.Namespace)
	if err != nil {
		return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
	}
	var entries []entry
	var uids []string
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.seq, &e.uid, &e.op); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
		}
		entries = append(entries, e)
		uids = append(uids, e.uid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
	}
	if len(entries) == 0 {
		return nil, next, nil
	}
	live, gone := map[string]*row{}, map[string]*row{}
	for _, side := range []struct {
		from string
		gone bool
		into map[string]*row
	}{{v.live, false, live}, {v.gone, true, gone}} {
		cols := v.cols
		if side.gone {
			cols += ", deleted_seq"
		}
		rows, err := tx.Query(ctx, `SELECT `+cols+` FROM `+side.from+` WHERE uid = ANY($1::uuid[])`, uids)
		if err != nil {
			return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
		}
		for rows.Next() {
			r, err := v.scan(rows, side.gone)
			if err != nil {
				rows.Close()
				return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
			}
			side.into[r.uid] = r
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
		}
	}
	for _, c := range v.children {
		rows, err := tx.Query(ctx, `SELECT uid::text, ord, `+c.cols+` FROM `+c.view+` WHERE uid = ANY($1::uuid[]) ORDER BY uid, ord`, uids)
		if err != nil {
			return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
		}
		items := map[string][]any{}
		for rows.Next() {
			uid, item, err := c.scan(rows)
			if err != nil {
				rows.Close()
				return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
			}
			if item != nil {
				items[uid] = append(items[uid], item)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, fmt.Errorf("clustarrlib: read the %s feed: %w", s.Kind, err)
		}
		for uid, list := range items {
			for _, r := range []*row{live[uid], gone[uid]} {
				if r != nil {
					c.attach(r.obj, list)
				}
			}
		}
	}
	var out []change
	for _, e := range entries {
		switch r, g := live[e.uid], gone[e.uid]; {
		case r != nil && r.version == e.seq:
			typ := watch.Modified
			if e.op == "A" {
				typ = watch.Added
			}
			out = append(out, change{typ: typ, obj: r.obj, version: r.version})
		case e.op == "D" && g != nil && g.deleted == e.seq:
			out = append(out, change{typ: watch.Deleted, obj: g.obj, version: e.seq})
		}
	}
	return out, next, nil
}

// sanitize is name as an identifier part: library_v1.mediafile_audio is
// library_v1_mediafile_audio.
func sanitize(name string) string {
	b := []byte(name)
	for i, c := range b {
		if c == '.' {
			b[i] = '_'
		}
	}
	return string(b)
}

// Verify holds the two readers to each other over every MediaFile and
// Episode, at the cutover (after the fence is down, before any workload
// starts): the JSON tables under jsonSchema (read on jsonPool, the
// conversion's role) and library_v1 (read on contractPool, as the contract
// role, so its grants and settings are proven on the real data) must give
// each object, by uid, the same clustarrobj.Object as cluster-plex reads it
// (clustarrobj.Differences). It answers each difference as "<kind> <uid>
// <field>"; none is the bar.
func Verify(ctx context.Context, jsonPool, contractPool *pgxpool.Pool, jsonSchema, namespace string) ([]string, error) {
	var diffs []string
	for _, k := range []struct{ kind, table string }{{"MediaFile", "mediafile"}, {"Episode", "episode"}} {
		read := func(src *Source) (map[string]*unstructured.Unstructured, error) {
			list, err := src.List(metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			out := map[string]*unstructured.Unstructured{}
			for _, u := range list.(*unstructured.UnstructuredList).Items {
				out[string(u.GetUID())] = u.DeepCopy()
			}
			return out, nil
		}
		fromJSON, err := read(&Source{Pool: jsonPool, Kind: k.kind, Table: k.table, Schema: jsonSchema, Namespace: namespace})
		if err != nil {
			return nil, err
		}
		fromContract, err := read(&Source{Pool: contractPool, Kind: k.kind, Table: k.table, Contract: true, Namespace: namespace})
		if err != nil {
			return nil, err
		}
		for uid, j := range fromJSON {
			c, ok := fromContract[uid]
			if !ok {
				diffs = append(diffs, k.kind+" "+uid+" missing from library_v1")
				continue
			}
			for _, f := range clustarrobj.Differences(clustarrobj.Of(j), clustarrobj.Of(c)) {
				diffs = append(diffs, k.kind+" "+uid+" "+f)
			}
		}
		for uid := range fromContract {
			if _, ok := fromJSON[uid]; !ok {
				diffs = append(diffs, k.kind+" "+uid+" missing from the JSON tables")
			}
		}
	}
	sort.Strings(diffs)
	return diffs, nil
}
