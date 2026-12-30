package main

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
	"github.com/mediactl/clusterplex/pkg/proxy"
)

const discoverSearchKey = "plex.discoverSearch"

// What plex.discoverSearch.mode may be.
const (
	discoverSearchOff     = "off"
	discoverSearchObserve = "observe"
	discoverSearchAdd     = "add"
)

// DiscoverSearchConfig is the proxy's part in a search of the library: the
// titles of Plex's cloud catalogue the library lacks, added to the server's
// own answer for the accounts Plex gives no cloud search (every managed
// account of a Plex Home; pkg/plex/search).
type DiscoverSearchConfig struct {
	// Mode is "off" (the default: searches are not looked at), "observe"
	// (every search still goes to Plex; the proxy counts which apps ask
	// which search, clusterplex_search_requests_total) or "add" (a search
	// that does not carry the server's own token is answered with Plex's
	// answer and the cloud's titles the caller's library lacks).
	Mode string `mapstructure:"mode"`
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
	return ds, nil
}

// searchDiverter is the proxy's Divert for a search of the library; none
// when plex.discoverSearch.mode is off. plexAddr is Plex, host:port.
func (m *Manager) searchDiverter(plexAddr string) proxy.Divert {
	return m.searchDiverterWith(plexAddr, prometheus.DefaultRegisterer)
}

// searchDiverterWith is searchDiverter with its metrics registered in reg.
//
// Every pod's proxy asks the cloud, lease or no lease. The lease keeps one
// pod on plex.tv because every pod shares the server's identity
// (pkg/plex/net.DefaultBlockedHosts); the cloud is asked with no token and
// no client identifier, so nothing of that identity is in the question. A
// deployment kept away from Plex's own services (block-plex-tv) asks it
// nothing all the same: there the searches are observed.
func (m *Manager) searchDiverterWith(plexAddr string, reg prometheus.Registerer) proxy.Divert {
	mode := m.Config.DiscoverSearch.Mode
	if mode != discoverSearchObserve && mode != discoverSearchAdd {
		return nil
	}
	log := logging.SubsystemLogger(m.Logger, "search")
	add := mode == discoverSearchAdd
	if add && m.Config.BlockPlexTV {
		log.Warn("plex.discoverSearch.mode is add and block-plex-tv is set: Plex's cloud catalogue is not asked, and searches are observed")
		add = false
	}
	s, err := plexsearch.New(plexsearch.Config{
		Plex:    plexAddr,
		Add:     add,
		Owner:   m.onlineToken,
		Metrics: plexsearch.NewMetrics(reg),
		Logger:  log,
	})
	if err != nil {
		log.Error("searches are left to Plex", "err", err)
		return nil
	}
	if add {
		log.Info("searches are answered with the titles of Plex's cloud catalogue the library lacks", "mode", mode)
	} else {
		log.Info("searches are observed", "mode", mode)
	}
	return s.Divert
}
