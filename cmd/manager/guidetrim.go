package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexbootstrap "github.com/mediactl/clusterplex/pkg/plex/bootstrap"
	"github.com/mediactl/clusterplex/pkg/plex/guidebuild"
)

const (
	// pmsKeepsAired is how long PMS keeps an airing after its end before
	// its purge takes it: on talos, 2026-12-02, "Purging 2530 airings which
	// completed in the past" was exactly the guide's airings over for three
	// hours or more.
	pmsKeepsAired = 3 * time.Hour
	// guideTrimAhead is how far ahead of PMS's purge the writer trims, so
	// that purge, which runs five minutes after its last one ended, finds
	// nothing: a trim behind it would leave it each pass's few airings,
	// and a pass that failed all of them.
	guideTrimAhead = 15 * time.Minute
	// guideTrimEvery is how often the writer trims the built guides.
	guideTrimEvery = 5 * time.Minute
)

// trimBuiltGuides runs on the lease holder, the guides' one writer, until
// ctx ends: every guideTrimEvery it takes out of each guide the managers
// built the airings over for longer than PMS keeps them, less
// guideTrimAhead (guidebuild.Trim says what goes with an airing, and why
// PMS cannot do it itself).
func (m *Manager) trimBuiltGuides(ctx context.Context) {
	log := logging.SubsystemLogger(m.Logger, "livetv.guide")
	t := time.NewTicker(guideTrimEvery)
	defer t.Stop()
	for {
		trimmed, err := m.trimBuiltGuidesOnce(ctx, time.Now())
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("Live TV: trim the aired airings out of the built guides; PMS works through them until a pass succeeds", "err", err)
		}
		for schema, n := range trimmed {
			if n.Airings > 0 {
				log.Info("Live TV: trimmed the aired airings out of a built guide", "guide", schema, "airings", n.Airings, "items", n.Items)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// trimBuiltGuidesOnce trims every built guide as of now and answers what
// each lost. A guide a build, a swap or a copy holds is left for the next
// pass, and so is the rest after one that fails.
func (m *Manager) trimBuiltGuidesOnce(ctx context.Context, now time.Time) (map[string]guidebuild.Trimmed, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	conn, err := m.connectGuides(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	schemas, err := plexbootstrap.BuiltGuideSchemas(ctx, conn)
	if err != nil {
		return nil, err
	}
	before := now.Add(-(pmsKeepsAired - guideTrimAhead))
	out := map[string]guidebuild.Trimmed{}
	for _, schema := range schemas {
		var n guidebuild.Trimmed
		ran, err := plexbootstrap.InBuiltGuide(ctx, conn, schema, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			n, err = guidebuild.Trim(ctx, tx, schema, before)
			return err
		})
		if err != nil {
			return out, err
		}
		if ran {
			out[schema] = n
		}
	}
	return out, nil
}
