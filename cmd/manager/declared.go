package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/logging"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plex/declared"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
)

// ConfigPath is where clustarr puts the Plex server's declaration (its
// ADR-0032): the server's preferences, the metadata providers and the
// libraries, whole. ?dryRun=true answers the plan and changes nothing. The
// declaration is kept on the config volume, which every pod mounts, and
// replaces the values' plex.preferences, plex.metadataProviders and
// plex.libraries wholesale while it is kept; a release ({"release":true})
// returns the server to the values. Nothing is ever deleted from Plex.
const ConfigPath = "/api/v1/config"

const (
	// configBodyLimit caps a declaration: a few kilobytes.
	configBodyLimit = 1 << 20
	configTimeout   = 5 * time.Minute
	// declaredPrefsEvery is how often each pod holds its Plex to the stored
	// declaration's preferences, as the logging section is re-read.
	declaredPrefsEvery = 10 * time.Second
	// maxPlanLines caps a plan's answer.
	maxPlanLines = 64
)

// The answer's sources and provider states: clustarr's pkg/plexpush spells
// them the same.
const (
	sourceDeclared     = "declared"
	sourceValues       = "values"
	providerRegistered = "registered"
	providerRefused    = "refused"
)

type providerResult struct {
	URI        string `json:"uri"`
	Identifier string `json:"identifier,omitempty"`
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
}

type libraryResult struct {
	Name       string   `json:"name"`
	SectionKey string   `json:"sectionKey,omitempty"`
	Agent      string   `json:"agent,omitempty"`
	Locations  []string `json:"locations,omitempty"`
	Drifted    bool     `json:"drifted,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// configResult is the answer to a declaration.
type configResult struct {
	DryRun     bool             `json:"dryRun,omitempty"`
	Source     string           `json:"source"`
	Hash       string           `json:"hash,omitempty"`
	Leader     string           `json:"leader,omitempty"`
	Providers  []providerResult `json:"providers,omitempty"`
	Libraries  []libraryResult  `json:"libraries,omitempty"`
	Undeclared []string         `json:"undeclared,omitempty"`
	Plan       []string         `json:"plan,omitempty"`
}

// declaredState is the pod's view of the stored declaration.
type declaredState struct {
	mu      sync.Mutex
	stored  declared.Stored
	ok      bool
	modTime time.Time
	size    int64
	// last is the holder's answer to the stored declaration, which answers
	// the same declaration put again.
	last *configResult
	// provisionMu holds one provisioning pass at a time: the loop's and a
	// put's.
	provisionMu sync.Mutex
}

func (m *Manager) declarationStore() declared.Store {
	return declared.Store{Path: filepath.Join(m.Config.PlexDir, "cluster-plex", "declaration.json")}
}

// storedDeclaration is the declaration on the config volume, re-read when
// the file changed; false when there is none. A file that does not read
// keeps the last one read.
func (m *Manager) storedDeclaration() (declared.Stored, bool) {
	s := &m.declared
	s.mu.Lock()
	defer s.mu.Unlock()
	store := m.declarationStore()
	fi, err := os.Stat(store.Path)
	if errors.Is(err, os.ErrNotExist) {
		s.stored, s.ok, s.modTime, s.size = declared.Stored{}, false, time.Time{}, 0
		return s.stored, false
	}
	if err == nil && s.ok && fi.ModTime().Equal(s.modTime) && fi.Size() == s.size {
		return s.stored, true
	}
	st, ok, err := store.Load()
	if err != nil {
		logging.SubsystemLogger(m.Logger, "declared").Error("the stored declaration does not read; the last one read stays", "path", store.Path, "err", err)
		return s.stored, s.ok
	}
	s.stored, s.ok = st, ok
	if fi != nil {
		s.modTime, s.size = fi.ModTime(), fi.Size()
	}
	return st, ok
}

func (m *Manager) pathMapper() clustarrwatch.Mapper {
	return clustarrwatch.NewMapper(m.Config.Clustarr.PathMappings)
}

// provision is what the provisioner reconciles: the stored declaration's
// providers and libraries, else the values'.
func (m *Manager) provision() plexprovision.Config {
	st, ok := m.storedDeclaration()
	if !ok {
		return m.Config.Provision
	}
	cfg, err := st.Provision(m.pathMapper())
	if err != nil {
		// Refused at the put; a mapping changed since. The libraries whose
		// folders map are still provisioned.
		logging.SubsystemLogger(m.Logger, "declared").Warn("a declared library's folder no longer maps", "err", err)
	}
	return cfg
}

// shape is what of a provisioning config the lease holder's other work is
// built from (the clustarr watch's providers, the seeder's titles, the
// collections' providers): a change of it restarts that work.
func shape(cfg plexprovision.Config) string {
	type lib struct {
		Name, Type, Provider string
		Former               []string
		Native               bool
	}
	var s struct {
		Providers []string
		Libraries []lib
	}
	for _, p := range cfg.Providers {
		s.Providers = append(s.Providers, p.URI)
	}
	for _, l := range cfg.Libraries {
		s.Libraries = append(s.Libraries, lib{l.Name, l.Type, l.Provider, l.FormerNames, l.Native})
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// enforcedPreferences is what goes into Preferences.xml at Plex's start:
// the stored declaration's preferences in place of the values'.
func (m *Manager) enforcedPreferences(externalURL string) map[string]string {
	c := m.Config
	if st, ok := m.storedDeclaration(); ok {
		c.Preferences = st.Prefs()
	}
	return c.EnforcedPreferences(externalURL)
}

// warnSuperseded says, once at start, which values keys a stored
// declaration replaces.
func (m *Manager) warnSuperseded() {
	if _, ok := m.storedDeclaration(); !ok {
		return
	}
	log := logging.SubsystemLogger(m.Logger, "declared")
	if len(m.Config.Preferences) > 0 {
		log.Warn("plex.preferences is set but a declaration from clustarr replaces it", "path", m.declarationStore().Path)
	}
	if len(m.Config.Provision.Providers) > 0 {
		log.Warn("plex.metadataProviders is set but a declaration from clustarr replaces it", "path", m.declarationStore().Path)
	}
	if len(m.Config.Provision.Libraries) > 0 {
		log.Warn("plex.libraries is set but a declaration from clustarr replaces it", "path", m.declarationStore().Path)
	}
}

// holdDeclaredPrefs holds this pod's Plex to the stored declaration's
// preferences, and returns the released ones to Plex's default, every
// declaredPrefsEvery. With no declaration it does nothing: the values'
// preferences are written into Preferences.xml at the start alone.
func (m *Manager) holdDeclaredPrefs(ctx context.Context) {
	for {
		if err := m.syncDeclaredPrefs(ctx); err != nil && ctx.Err() == nil {
			logging.SubsystemLogger(m.Logger, "declared").Debug("hold the declared preferences", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(declaredPrefsEvery):
		}
	}
}

// syncDeclaredPrefs writes this pod's Plex's preferences that differ from
// the stored declaration's.
func (m *Manager) syncDeclaredPrefs(ctx context.Context) error {
	st, ok := m.storedDeclaration()
	if !ok {
		return nil
	}
	pms := m.pms()
	have, err := pms.ServerPrefs(ctx)
	if err != nil {
		return err
	}
	set := prefChanges(st, have)
	if len(set) == 0 {
		return nil
	}
	if err := pms.SetServerPrefs(ctx, set); err != nil {
		return err
	}
	logging.SubsystemLogger(m.Logger, "declared").Info("held Plex to the declared preferences", "changed", slices.Sorted(maps.Keys(set)))
	return nil
}

// prefChanges are the writes that bring have to st: each declared
// preference not at its value, and each released one not at Plex's
// default. A preference Plex does not have is not sent.
func prefChanges(st declared.Stored, have map[string]plexapi.ServerPref) map[string]string {
	set := map[string]string{}
	for name, want := range st.Prefs() {
		if p, ok := have[name]; ok && !samePref(p.Value, want) {
			set[name] = want
		}
	}
	for _, name := range st.Released {
		if p, ok := have[name]; ok && !samePref(p.Value, p.Default) {
			set[name] = p.Default
		}
	}
	return set
}

func samePref(a, b string) bool {
	norm := func(v string) string {
		switch v {
		case "true":
			return "1"
		case "false":
			return "0"
		}
		return v
	}
	return norm(a) == norm(b)
}

func (m *Manager) registerConfig(mux *http.ServeMux) {
	mux.HandleFunc("PUT "+ConfigPath, m.handleConfig)
}

// handleConfig takes a declaration on any pod: checked here, applied by
// the lease holder, to which any other pod forwards it.
func (m *Manager) handleConfig(w http.ResponseWriter, r *http.Request) {
	dryRun := false
	if v := r.URL.Query().Get("dryRun"); v != "" {
		var err error
		if dryRun, err = strconv.ParseBool(v); err != nil {
			http.Error(w, "dryRun is true or false", http.StatusBadRequest)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), configTimeout)
	defer cancel()
	forwarded := r.Header.Get(forwardedHeader) != ""
	if !forwarded && !m.mayWriteLibrary(ctx, r.Header.Get("X-Plex-Token")) {
		http.Error(w, "a valid X-Plex-Token is required", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, configBodyLimit))
	if err != nil {
		http.Error(w, "read the declaration: "+err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	var d declared.Declaration
	if err := json.Unmarshal(body, &d); err != nil {
		http.Error(w, "the declaration does not parse: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := d.Validate(m.pathMapper()); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, declared.ErrUnmapped) {
			status = http.StatusUnprocessableEntity
		}
		http.Error(w, err.Error(), status)
		return
	}
	if !m.holdsLease() {
		if forwarded {
			http.Error(w, "this pod does not hold the lease (it moved); try again", http.StatusConflict)
			return
		}
		m.forwardLibrary(ctx, w, r, body)
		return
	}
	var res configResult
	switch {
	case dryRun:
		res, err = m.planDeclaration(ctx, d)
	case d.Release:
		res, err = m.releaseDeclaration(ctx)
	default:
		res, err = m.applyDeclaration(ctx, d)
	}
	if err != nil {
		logging.SubsystemLogger(m.Logger, "declared").Warn("a declaration was not taken", "err", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// applyDeclaration keeps d, provisions it at once, and holds this pod's
// preferences to it; the other pods follow within declaredPrefsEvery.
func (m *Manager) applyDeclaration(ctx context.Context, d declared.Declaration) (configResult, error) {
	s := &m.declared
	prev, had := m.storedDeclaration()
	s.mu.Lock()
	if had && prev.Hash == d.Hash && d.Hash != "" && s.last != nil {
		last := *s.last
		s.mu.Unlock()
		return last, nil
	}
	s.mu.Unlock()
	before := shape(m.provision())
	if _, err := m.declarationStore().Save(prev, d); err != nil {
		return configResult{}, fmt.Errorf("keep the declaration: %w", err)
	}
	cfg := m.provision()
	res, err := m.provisionNow(ctx, cfg)
	if err != nil {
		return configResult{}, err
	}
	res.Source, res.Hash = sourceDeclared, d.Hash
	if err := m.syncDeclaredPrefs(ctx); err != nil {
		logging.SubsystemLogger(m.Logger, "declared").Warn("the declared preferences were not written on the lease holder yet", "err", err)
	}
	s.mu.Lock()
	s.last = &res
	s.mu.Unlock()
	if shape(cfg) != before {
		m.restartLeaderWork()
	}
	return res, nil
}

// releaseDeclaration forgets the stored declaration: the values apply
// again. Nothing in Plex changes until the values' own pass.
func (m *Manager) releaseDeclaration(ctx context.Context) (configResult, error) {
	before := shape(m.provision())
	if err := m.declarationStore().Remove(); err != nil {
		return configResult{}, fmt.Errorf("forget the declaration: %w", err)
	}
	s := &m.declared
	s.mu.Lock()
	s.last = nil
	s.mu.Unlock()
	if shape(m.provision()) != before {
		m.restartLeaderWork()
	}
	_ = ctx
	return configResult{Source: sourceValues, Leader: m.Config.PodName}, nil
}

// planDeclaration is what applying d would change, read from Plex and
// written nowhere.
func (m *Manager) planDeclaration(ctx context.Context, d declared.Declaration) (configResult, error) {
	cfg, err := d.Provision(m.pathMapper())
	if err != nil {
		return configResult{}, err
	}
	pms := m.pms()
	p := &plexprovision.Provisioner{PMS: pms, Config: cfg, Logger: logging.SubsystemLogger(m.Logger, "declared")}
	plan, err := p.Plan(ctx)
	if err != nil {
		return configResult{}, err
	}
	have, err := pms.ServerPrefs(ctx)
	if err != nil {
		return configResult{}, err
	}
	prev, had := m.storedDeclaration()
	next := declared.Stored{Declaration: d}
	for name := range prev.Prefs() {
		if _, ok := d.Prefs()[name]; !ok {
			next.Released = append(next.Released, name)
		}
	}
	changes := prefChanges(next, have)
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		plan = append(plan, fmt.Sprintf("set preference %s from %q to %q", name, have[name].Value, changes[name]))
	}
	sections, err := pms.Sections(ctx)
	if err != nil {
		return configResult{}, err
	}
	res := configResult{
		DryRun: true, Source: sourceValues, Hash: d.Hash, Leader: m.Config.PodName,
		Libraries: sectionResults(cfg, sections, plexprovision.Outcome{}), Undeclared: undeclared(cfg, sections),
	}
	if had {
		res.Source = sourceDeclared
	}
	if len(plan) > maxPlanLines {
		plan = append(plan[:maxPlanLines-1], fmt.Sprintf("... and %d more", len(plan)-maxPlanLines+1))
	}
	res.Plan = plan
	return res, nil
}

// provisionNow runs one provisioning pass of cfg, under the loop's lock,
// and answers what came of it.
func (m *Manager) provisionNow(ctx context.Context, cfg plexprovision.Config) (configResult, error) {
	s := &m.declared
	s.provisionMu.Lock()
	defer s.provisionMu.Unlock()
	pms := m.pms()
	p := &plexprovision.Provisioner{PMS: pms, Config: cfg, Logger: logging.SubsystemLogger(m.Logger, "provision")}
	res, runErr := p.Run(ctx)
	m.Metrics.ProvisionRuns.WithLabelValues(string(res)).Inc()
	if keys := p.Keys(); keys != nil && m.pool != nil {
		m.recordSections(keys, m.locationsOf(ctx))
	}
	sections, err := pms.Sections(ctx)
	if err != nil {
		return configResult{}, errors.Join(runErr, err)
	}
	providers, err := pms.Providers(ctx)
	if err != nil {
		return configResult{}, errors.Join(runErr, err)
	}
	out := p.Outcome()
	result := configResult{Leader: m.Config.PodName, Libraries: sectionResults(cfg, sections, out), Undeclared: undeclared(cfg, sections)}
	for _, ref := range cfg.Providers {
		pr := providerResult{URI: ref.URI, State: providerRegistered}
		if i := slices.IndexFunc(providers, func(p plexapi.Provider) bool { return p.URI == ref.URI }); i >= 0 {
			pr.Identifier = providers[i].Identifier
		}
		if err, ok := out.Refused[ref.URI]; ok {
			pr.State, pr.Message = providerRefused, err.Error()
		}
		result.Providers = append(result.Providers, pr)
	}
	return result, nil
}

// sectionResults is each library as Plex holds it.
func sectionResults(cfg plexprovision.Config, sections []plexapi.Section, out plexprovision.Outcome) []libraryResult {
	var res []libraryResult
	for _, lib := range cfg.Libraries {
		lr := libraryResult{Name: lib.Name, Drifted: out.Drifted[lib.Name]}
		if i := slices.IndexFunc(sections, func(s plexapi.Section) bool { return s.Title == lib.Name }); i >= 0 {
			s := sections[i]
			lr.SectionKey, lr.Agent = s.Key, s.Agent
			for _, l := range s.Location {
				lr.Locations = append(lr.Locations, l.Path)
			}
		}
		if err, ok := out.Failed[lib.Name]; ok {
			lr.Error = err.Error()
		}
		res = append(res, lr)
	}
	return res
}

// undeclared are Plex's sections no library names, by title or a former
// one: kept, never deleted.
func undeclared(cfg plexprovision.Config, sections []plexapi.Section) []string {
	names := map[string]bool{}
	for _, l := range cfg.Libraries {
		names[l.Name] = true
		for _, f := range l.FormerNames {
			names[f] = true
		}
	}
	var out []string
	for _, s := range sections {
		if !names[s.Title] {
			out = append(out, s.Title)
		}
	}
	return out
}

// restartLeaderWork rebuilds the lease holder's work on the configuration
// as it now is, when the pod still holds the lease.
func (m *Manager) restartLeaderWork() {
	m.mu.RLock()
	parent := m.leaderParent
	holds := m.stopLeader != nil
	m.mu.RUnlock()
	if !holds || parent == nil || parent.Err() != nil {
		return
	}
	logging.SubsystemLogger(m.Logger, "declared").Info("the declared libraries or providers changed; restarting the lease holder's work")
	m.startLeaderWork(parent)
}
