package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-viper/mapstructure/v2"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"

	"github.com/mediactl/clusterplex/pkg/logging"
	"github.com/mediactl/clusterplex/pkg/plexposters"
	"github.com/mediactl/clusterplex/pkg/proxy"
)

const compactPostersKey = "plex.compactPosters"

// What plex.compactPosters.mode may be.
const (
	compactPostersOff     = "off"
	compactPostersObserve = "observe"
	compactPostersServe   = "serve"
)

// CompactPostersConfig is the proxy's part in clustarr's compact posters
// (clustarr's design of 2026-11-27, §5.4): a small poster a client asks
// Plex for is to be answered with the rendition whose badges and title
// image are drawn larger.
type CompactPostersConfig struct {
	// Mode is "off" (the default: poster requests are not looked at),
	// "observe" (every request still goes to Plex; the proxy counts what
	// clients ask for, clusterplex_poster_requests_total, and logs one line
	// per distinct kind of request) or "serve" (a small poster request is
	// answered with clustarr's compact rendition).
	Mode string `mapstructure:"mode"`
	// Rules say which requests are small. "serve" with none observes: a
	// manager that refuses to start is a Plex that does not.
	Rules []plexposters.Rule `mapstructure:"rules"`
}

// Observes reports whether the proxy looks at poster requests.
func (c CompactPostersConfig) Observes() bool {
	return c.Mode == compactPostersObserve || c.Mode == compactPostersServe
}

func loadCompactPosters(v *viper.Viper) (CompactPostersConfig, error) {
	var cp CompactPostersConfig
	if err := v.UnmarshalKey(compactPostersKey, &cp, func(dc *mapstructure.DecoderConfig) { dc.WeaklyTypedInput = true }); err != nil {
		return cp, fmt.Errorf("read %s: %w", compactPostersKey, err)
	}
	switch cp.Mode {
	case "":
		cp.Mode = compactPostersOff
	case compactPostersOff, compactPostersObserve, compactPostersServe:
	default:
		return cp, fmt.Errorf("%s.mode: %q is not off, observe or serve", compactPostersKey, cp.Mode)
	}
	for i, rule := range cp.Rules {
		if rule.MaxWidth <= 0 {
			return cp, fmt.Errorf("%s.rules[%d].maxWidth: %d is not a width in pixels", compactPostersKey, i, rule.MaxWidth)
		}
	}
	return cp, nil
}

// rowQuery is a row's poster as Plex holds it, and its library.
const rowQuery = `SELECT COALESCE(user_thumb_url, ''), COALESCE(library_section_id, 0) FROM metadata_items WHERE id = $1`

var errNoPool = errors.New("the manager has no database pool")

// posterRow is a row's user_thumb_url and library section; an empty thumb
// when the row is not there.
func (m *Manager) posterRow(ctx context.Context, id int64) (thumb string, section int64, err error) {
	if m.pool == nil {
		return "", 0, errNoPool
	}
	err = m.pool.QueryRow(ctx, rowQuery, id).Scan(&thumb, &section)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	return thumb, section, err
}

// postersDiverter is the proxy's Divert for the posters clients ask for;
// none when plex.compactPosters.mode is off. plexAddr is Plex, host:port.
func (m *Manager) postersDiverter(ctx context.Context, plexAddr string) proxy.Divert {
	return m.postersDiverterWith(ctx, plexAddr, prometheus.DefaultRegisterer)
}

// postersDiverterWith is postersDiverter with its metrics registered in
// reg. In observe it claims no request; in serve a small poster request is
// answered with clustarr's compact rendition (pkg/plexposters.Server) and
// any other is left to Plex. Its loops, reading the rows asked about and
// following clustarr's pairing list, run until ctx ends.
func (m *Manager) postersDiverterWith(ctx context.Context, plexAddr string, reg prometheus.Registerer) proxy.Divert {
	cp := m.Config.CompactPosters
	if !cp.Observes() {
		return nil
	}
	log := logging.SubsystemLogger(m.Logger, "posters")
	metrics := plexposters.NewMetrics(reg)
	o := &plexposters.Observer{
		Thumb: func(ctx context.Context, id int64) (string, error) {
			thumb, _, err := m.posterRow(ctx, id)
			return thumb, err
		},
		Metrics: metrics,
		Logger:  log,
	}
	ui := m.Config.Clustarr.UIURL
	var pairs *plexposters.Pairs
	if ui != "" {
		pairs = &plexposters.Pairs{URL: ui, Logger: log}
		o.Paired = pairs.Has
		go func() { _ = pairs.Run(ctx) }()
	}
	go func() { _ = o.Run(ctx) }()
	if cp.Mode != compactPostersServe {
		log.Info("poster requests are observed", "mode", cp.Mode)
		return o.Divert
	}
	if len(cp.Rules) == 0 {
		log.Warn("plex.compactPosters.mode is serve and plex.compactPosters.rules is empty: no poster request is small, and poster requests are observed")
		return o.Divert
	}
	if pairs == nil {
		log.Warn("plex.compactPosters.mode is serve and plex.clustarr.uiURL is not set: there is no compact poster to serve, and poster requests are observed")
		return o.Divert
	}
	s := &plexposters.Server{
		Observer: o,
		Rules:    cp.Rules,
		Row:      m.posterRow,
		Pairs:    pairs,
		Access:   &plexposters.Access{Target: plexAddr},
		Twins:    &plexposters.Twins{URL: ui, Logger: log},
		Metrics:  metrics,
		Logger:   log,
	}
	widths := make([]int, len(cp.Rules))
	for i, rule := range cp.Rules {
		widths[i] = rule.MaxWidth
	}
	log.Info("small poster requests are answered with clustarr's compact posters", "mode", cp.Mode, "max_widths", widths)
	return s.Divert
}
