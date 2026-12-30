package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
	"github.com/mediactl/clusterplex/pkg/proxy"
)

const discoverSearchKey = "plex.discoverSearch"

// What plex.discoverSearch.mode and .accounts may be.
const (
	discoverSearchOff     = "off"
	discoverSearchObserve = "observe"
	discoverSearchAdd     = "add"

	discoverSearchManaged  = "managed"
	discoverSearchEveryone = "everyone"
)

// searchSettingsEvery is how often a search has the config file looked at
// again, at most.
const searchSettingsEvery = 5 * time.Second

// DiscoverSearchConfig is the proxy's part in a search of the library: the
// titles of Plex's cloud catalogue the library lacks, added to the server's
// own answer for the accounts Plex gives no cloud search (every managed
// account of a Plex Home; pkg/plex/search).
type DiscoverSearchConfig struct {
	// Mode is "off" (the default: searches are not looked at), "observe"
	// (every search still goes to Plex; the proxy counts which apps ask
	// which search, clusterplex_search_requests_total) or "add" (a search
	// of an account Accounts takes in is answered with Plex's answer and
	// the cloud's titles the caller's library lacks).
	Mode string `mapstructure:"mode"`
	// Accounts is who add adds the titles for: "managed" (the default:
	// the managed accounts of the owner's Plex Home alone; owner,
	// 2026-12-30: "Only managed accounts") or "everyone" (every account
	// but the owner's).
	Accounts string `mapstructure:"accounts"`
	// RestrictionProfiles has a managed account under a restriction
	// profile (Younger Kid, Older Kid, Teen) take the titles too. Off
	// unless set: the cloud's titles carry no content rating, so such an
	// account would be shown everything the words match.
	RestrictionProfiles bool `mapstructure:"restrictionProfiles"`
}

func loadDiscoverSearch(v *viper.Viper) (DiscoverSearchConfig, error) {
	var ds DiscoverSearchConfig
	if err := v.UnmarshalKey(discoverSearchKey, &ds); err != nil {
		return ds, fmt.Errorf("read %s: %w", discoverSearchKey, err)
	}
	switch ds.Mode {
	case "":
		ds.Mode = discoverSearchOff
	case discoverSearchOff, discoverSearchObserve, discoverSearchAdd:
	default:
		return ds, fmt.Errorf("%s.mode: %q is not off, observe or add", discoverSearchKey, ds.Mode)
	}
	switch ds.Accounts {
	case "":
		ds.Accounts = discoverSearchManaged
	case discoverSearchManaged, discoverSearchEveryone:
	default:
		return ds, fmt.Errorf("%s.accounts: %q is not managed or everyone", discoverSearchKey, ds.Accounts)
	}
	return ds, nil
}

// searchSettings is plex.discoverSearch as the config file states it now:
// the file is read again when it changed, as its logging section is, so
// that who gains the titles, and whether anyone does, changes with no
// restart of the manager, which would be a restart of Plex. A file that
// does not read, or states what the section may not be, keeps the last
// settings and is said once.
type searchSettings struct {
	// path is the config file; empty keeps what the manager started with.
	path  string
	every time.Duration
	log   *slog.Logger

	mu      sync.Mutex
	cur     DiscoverSearchConfig
	checked time.Time
	mark    searchFileMark
	marked  bool
	bad     bool
}

// searchFileMark is what a stat says of the config file; a mounted
// ConfigMap changes by its symlink's target.
type searchFileMark struct {
	size    int64
	modTime time.Time
	target  string
}

func (s *searchSettings) current() DiscoverSearchConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" || time.Since(s.checked) < s.every {
		return s.cur
	}
	s.checked = time.Now()
	info, err := os.Stat(s.path)
	if err != nil {
		return s.cur
	}
	target, _ := filepath.EvalSymlinks(s.path)
	mark := searchFileMark{size: info.Size(), modTime: info.ModTime(), target: target}
	if s.marked && mark == s.mark {
		return s.cur
	}
	s.mark, s.marked = mark, true
	v := viper.New()
	v.SetConfigFile(s.path)
	err = v.ReadInConfig()
	var next DiscoverSearchConfig
	if err == nil {
		next, err = loadDiscoverSearch(v)
	}
	if err != nil {
		if !s.bad {
			s.log.Warn("the config file's "+discoverSearchKey+" does not read; the last settings stay", "path", s.path, "err", err)
			s.bad = true
		}
		return s.cur
	}
	s.bad = false
	if next != s.cur {
		s.log.Info(discoverSearchKey+" changed", "mode", next.Mode, "accounts", next.Accounts, "restrictionProfiles", next.RestrictionProfiles)
		s.cur = next
	}
	return s.cur
}

// searchDiverter is the proxy's Divert for a search of the library; none
// when plex.discoverSearch.mode is off at the manager's start. plexAddr is
// Plex, host:port.
func (m *Manager) searchDiverter(ctx context.Context, plexAddr string) proxy.Divert {
	// The accounts are read through this pod's own plex.tv relay, which
	// has the plex.tv lease holder ask (plextv.go).
	relay := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(m.Config.ProbePort)) + PlexTVPrefix
	return m.searchDiverterWith(ctx, plexAddr, prometheus.DefaultRegisterer, relay)
}

// searchDiverterWith is searchDiverter with its metrics registered in reg
// and the accounts read at accountsURL.
//
// Whether searches are looked at is decided at the start: with a divert,
// the proxy ends TLS. What the divert does then follows the config file:
// mode (off leaves every search to Plex, uncounted), accounts and
// restrictionProfiles.
//
// Every pod's proxy asks the cloud, lease or no lease. The lease keeps one
// pod on plex.tv because every pod shares the server's identity
// (pkg/plex/net.DefaultBlockedHosts); the cloud is asked with no token and
// no client identifier, so nothing of that identity is in the question.
// Whose a token is is plex.tv's to say, with the server's own token: that
// is asked by the lease holder alone, through the relay. A deployment kept
// away from Plex's own services (block-plex-tv) asks neither: there the
// searches are observed.
func (m *Manager) searchDiverterWith(ctx context.Context, plexAddr string, reg prometheus.Registerer, accountsURL string) proxy.Divert {
	start := m.Config.DiscoverSearch
	if start.Mode != discoverSearchObserve && start.Mode != discoverSearchAdd {
		return nil
	}
	log := logging.SubsystemLogger(m.Logger, "search")
	blocked := m.Config.BlockPlexTV
	if blocked && start.Mode == discoverSearchAdd {
		log.Warn("plex.discoverSearch.mode is add and block-plex-tv is set: Plex's cloud catalogue is not asked, and searches are observed")
	}
	settings := &searchSettings{path: m.Config.ConfigFile, every: searchSettingsEvery, log: log, cur: start}
	cfg := plexsearch.Config{
		Plex: plexAddr,
		Rule: func() plexsearch.Rule {
			now := settings.current()
			return plexsearch.Rule{
				Add:                 now.Mode == discoverSearchAdd && !blocked,
				Everyone:            now.Accounts == discoverSearchEveryone,
				RestrictionProfiles: now.RestrictionProfiles,
			}
		},
		Owner:   m.onlineToken,
		Metrics: plexsearch.NewMetrics(reg),
		Logger:  log,
	}
	if !blocked {
		accounts := &plexaccounts.Directory{URL: accountsURL, Token: m.onlineToken, Logger: log}
		go func() { _ = accounts.Run(ctx) }()
		cfg.Who = accounts.Lookup
	}
	s, err := plexsearch.New(cfg)
	if err != nil {
		log.Error("searches are left to Plex", "err", err)
		return nil
	}
	log.Info("searches of the library are looked at", "mode", start.Mode, "accounts", start.Accounts, "restrictionProfiles", start.RestrictionProfiles)
	return func(ctx context.Context, req *http.Request) (*http.Response, bool) {
		if settings.current().Mode == discoverSearchOff {
			return nil, false
		}
		return s.Divert(ctx, req)
	}
}
