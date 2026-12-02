// Command seedkeybridge carries Plex's media rows across clustarr's cutover
// to its library_v1 contract without a re-seed (clustarr's native-columns
// design, section 4: the exact bridge). It reads every MediaFile from
// clustarr's JSON tables and computes, with this reader's code, the seed
// key each row was stamped with today and the v2 key a library_v1 read
// gives; then, in Plex's database, a row whose stored key is its file's
// current old key takes the v2 key, and every other row is left for the
// reconcile to seed. The keys of the rows it stamps are saved to a file:
// for a rollback of cluster-plex to the old reader, -restore puts the old
// ones back where a row still holds the v2 key. It writes only with -write.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mediactl/clusterplex/pkg/clustarrlib"
	"github.com/mediactl/clusterplex/pkg/clustarrobj"
	"github.com/mediactl/clusterplex/pkg/plexproject"
)

func main() {
	var (
		clustarrDSN = flag.String("clustarr-dsn", os.Getenv("CLUSTARR_LIBRARY_DSN"), "clustarr's library database (its JSON tables)")
		schema      = flag.String("schema", "library", "the schema holding clustarr's JSON tables: library, or library_json after the conversion renamed it")
		plexDSN     = flag.String("plex-dsn", os.Getenv("PLEX_DSN"), "Plex's database, its search_path at Plex's schema")
		out         = flag.String("old-keys", "seedkeys-old.json", "where the stamped rows' old keys are saved")
		write       = flag.Bool("write", false, "stamp the rows; without it, count only")
		contractDSN = flag.String("contract-dsn", os.Getenv("CLUSTARR_LIBRARY_CONTRACT_DSN"), "-verify: clustarr's library as the contract role, which reads library_v1")
		verify      = flag.Bool("verify", false, "hold the two readers to each other: every MediaFile and Episode read from the JSON tables (-schema) and through library_v1 must be the same object as cluster-plex reads it; any difference fails")
		restore     = flag.String("restore", "", "undo a bridge for a rollback: put back the old keys this file (the bridge's -old-keys) holds, where a row still holds the v2 key it was given")
	)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *verify {
		if err := check(context.Background(), log, *clustarrDSN, *contractDSN, *schema); err != nil {
			log.Error("the readers differ", "err", err)
			os.Exit(1)
		}
		return
	}
	if *restore != "" {
		if err := undo(context.Background(), log, *plexDSN, *restore, *write); err != nil {
			log.Error("the restore failed", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(context.Background(), log, *clustarrDSN, *schema, *plexDSN, *out, *write); err != nil {
		log.Error("the bridge failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, clustarrDSN, schema, plexDSN, out string, write bool) error {
	keys, err := fileKeys(ctx, clustarrDSN, schema)
	if err != nil {
		return err
	}
	log.Info("read clustarr's files", "files", len(keys))
	plex, err := pgx.Connect(ctx, plexDSN)
	if err != nil {
		return fmt.Errorf("connect to Plex's database: %w", err)
	}
	defer func() { _ = plex.Close(ctx) }()
	tx, err := plex.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rep, err := plexproject.BridgeSeedKeys(ctx, tx, keys, write)
	if err != nil {
		return err
	}
	saved, err := json.Marshal(rep.Keys)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, saved, 0o600); err != nil {
		return fmt.Errorf("save the old keys: %w", err)
	}
	if write {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	log.Info("the bridge", "write", write, "rows", rep.Rows, "stamped", rep.Stamped, "stale", rep.Stale, "unknown", rep.Unknown, "oldKeys", out)
	return nil
}

// check is -verify: it fails on any difference between the readers,
// naming the first of them.
func check(ctx context.Context, log *slog.Logger, dsn, contractDSN, schema string) error {
	if contractDSN == "" {
		return fmt.Errorf("-verify reads library_v1 as the contract role: set -contract-dsn")
	}
	jsonPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer jsonPool.Close()
	contractPool, err := pgxpool.New(ctx, contractDSN)
	if err != nil {
		return err
	}
	defer contractPool.Close()
	diffs, err := clustarrlib.Verify(ctx, jsonPool, contractPool, schema, "")
	if err != nil {
		return err
	}
	if len(diffs) > 0 {
		shown := diffs
		if len(shown) > 20 {
			shown = shown[:20]
		}
		return fmt.Errorf("%d differences, the first: %v", len(diffs), shown)
	}
	log.Info("the readers agree on every MediaFile and Episode")
	return nil
}

// undo puts back the old keys a bridge saved, compare-then-write.
func undo(ctx context.Context, log *slog.Logger, plexDSN, file string, write bool) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	keys := map[int64]plexproject.SeedKeys{}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	plex, err := pgx.Connect(ctx, plexDSN)
	if err != nil {
		return fmt.Errorf("connect to Plex's database: %w", err)
	}
	defer func() { _ = plex.Close(ctx) }()
	tx, err := plex.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rep, err := plexproject.RestoreSeedKeys(ctx, tx, keys, write)
	if err != nil {
		return err
	}
	if write {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	log.Info("the restore", "write", write, "restored", rep.Restored, "moved", rep.Moved)
	return nil
}

// fileKeys streams every MediaFile from clustarr's JSON tables and keeps
// only its two keys, by uid: today's (old) and the v2 form.
func fileKeys(ctx context.Context, dsn, schema string) (map[string]plexproject.SeedKeys, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect to clustarr's library: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	// The deployed reader's own statement and decode: the old key is the
	// one it computed (clustarrlib.DecodeRow).
	rows, err := conn.Query(ctx, `SELECT `+clustarrlib.ObjectSQL+` FROM `+pgx.Identifier{schema, "mediafile"}.Sanitize()+` o`)
	if err != nil {
		return nil, fmt.Errorf("read clustarr's files: %w", err)
	}
	defer rows.Close()
	keys := map[string]plexproject.SeedKeys{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		u, err := clustarrlib.DecodeRow(body)
		if err != nil {
			return nil, fmt.Errorf("decode a file: %w", err)
		}
		o := clustarrobj.Of(u)
		keys[string(u.GetUID())] = plexproject.SeedKeys{Old: o.SeedKey, New: clustarrobj.SeedKeyV2(o)}
	}
	return keys, rows.Err()
}
