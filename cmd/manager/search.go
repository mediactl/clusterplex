package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
// account of a Plex Home; pkg/plex/search). An account is shown those its
// share lets it be shown: a title whose content rating the share, or the
// restriction profile the account is under, does not allow is not added.
type DiscoverSearchConfig struct {
	// Mode is "off" (the default: searches are not looked at), "observe"
	// (every search still goes to Plex; the proxy counts which apps ask
	// which search, clusterplex_search_requests_total) or "add" (a search
	// of an account Accounts takes in is answered with Plex's answer and
	// the cloud's titles the caller's library lacks). With add, a search
	// of the library by Plex for iOS that names livetv also gains the rows
	// of the server's Live TV guide, whoever asks (pkg/plex/search,
	// guide.go): that app asks the guide nowhere else.
	Mode string `mapstructure:"mode"`
	// Accounts is who add adds the titles for: "managed" (the default:
	// the managed accounts of the owner's Plex Home alone; owner,
	// 2026-12-30: "Only managed accounts") or "everyone" (every account
	// plex.tv lists for the server but the owner's).
	Accounts string `mapstructure:"accounts"`
	// Trial is a trial of the cloud's titles in an app that does not ask
	// for them and is not yet one the rule gives them to (Plex for iOS is:
	// its rows and its page were found by one, and are the rule's own
	// now): the accounts it names, of those Accounts takes in, gain the
	// titles in such a search, each row reshaped by the steps it lists in
	// place of the rule's (pkg/plex/search, trial.go). The chart renders
	// none of it: it is written into the config file by hand for as long
	// as a trial runs, and is read as the rest of the section is, with no
	// restart.
	Trial DiscoverSearchTrial `mapstructure:"trial"`
}

// DiscoverSearchTrial is plex.discoverSearch.trial.
type DiscoverSearchTrial struct {
	// Accounts are the plex.tv ids of the accounts on trial; with none
	// there is no trial.
	Accounts []int64 `mapstructure:"accounts"`
	// Shape is the steps a title's row goes through, in order: "-field"
	// drops a field of its metadata, "+field=value" sets one (value as
	// JSON when it is JSON, else as text), "image" gives it an Image list
	// from its thumb and art, "genre" has each Genre name its tag alone.
	// With none the rows are as the cloud wrote them.
	Shape []string `mapstructure:"shape"`
	// Page is the steps the metadata of a title's page goes through, in
	// the same words, and "@field=value" sets a field of the page's
	// container: an account on trial is answered the page of a cloud
	// title, which Plex has none of (pkg/plex/search, title.go).
	Page []string `mapstructure:"page"`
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
	if _, err := plexsearch.ParseShape(ds.Trial.Shape); err != nil {
		return ds, fmt.Errorf("%s.trial.shape: %w", discoverSearchKey, err)
	}
	if _, err := plexsearch.ParseShape(ds.Trial.Page); err != nil {
		return ds, fmt.Errorf("%s.trial.page: %w", discoverSearchKey, err)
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

// rule is what the settings have a search do. blocked is a deployment kept
// away from Plex's own services: there nothing is added.
func (c DiscoverSearchConfig) rule(blocked bool) plexsearch.Rule {
	// The steps read: loadDiscoverSearch refuses a section whose do not.
	shape, _ := plexsearch.ParseShape(c.Trial.Shape)
	page, _ := plexsearch.ParseShape(c.Trial.Page)
	return plexsearch.Rule{
		Add:      c.Mode == discoverSearchAdd && !blocked,
		Everyone: c.Accounts == discoverSearchEveryone,
		// The guide is the server's own and needs nothing of Plex's
		// services, but a deployment kept away from them observes, as it
		// says at its start.
		Guide: c.Mode == discoverSearchAdd && !blocked,
		Trial: plexsearch.Trial{Accounts: c.Trial.Accounts, Shape: shape, Page: page},
	}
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
	if !reflect.DeepEqual(next, s.cur) {
		s.log.Info(discoverSearchKey+" changed", "mode", next.Mode, "accounts", next.Accounts,
			"trialAccounts", len(next.Trial.Accounts), "trialShape", next.Trial.Shape, "trialPage", next.Trial.Page)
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
// mode (off leaves every search to Plex, uncounted) and accounts.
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
		Plex:    plexAddr,
		Rule:    func() plexsearch.Rule { return settings.current().rule(blocked) },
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
	log.Info("searches of the library are looked at", "mode", start.Mode, "accounts", start.Accounts)
	return func(ctx context.Context, req *http.Request) (*http.Response, bool) {
		if settings.current().Mode == discoverSearchOff {
			return nil, false
		}
		return s.Divert(ctx, req)
	}
}
