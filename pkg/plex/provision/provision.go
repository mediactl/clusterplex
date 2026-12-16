package provision

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// errNoLogger is what a type nobody handed a Logger answers where its work
// starts (the 2026-11-10 structured-logging design §5): it invents none.
var errNoLogger = errors.New("provision: Logger is required")

// ProviderRef is a provider to register, by its root.
type ProviderRef struct {
	URI string `mapstructure:"uri"`
}

// Library is a library section to create on a provider's agent.
type Library struct {
	Name      string   `mapstructure:"name"`
	Type      string   `mapstructure:"type"`
	Provider  string   `mapstructure:"provider"`
	Language  string   `mapstructure:"language"`
	Locations []string `mapstructure:"locations"`
	// FormerNames are the titles the library had before Name. A section
	// of the library's type under one of them, when none is titled Name,
	// is renamed to Name in place rather than a second library created;
	// and whatever names a library by title (a PlexCollection's or a
	// PlexHubLayout's spec.library) may go on using a former name.
	FormerNames []string `mapstructure:"formerNames"`
	// SwitchAgent lets the provisioner move an existing library of this
	// name onto the provider's agent. Off, a library on another agent is
	// reported as drifted and left alone.
	SwitchAgent bool `mapstructure:"switchAgent"`
	// Preferences are the library's own settings (its "Advanced" page,
	// /library/sections/{key}/prefs) the operator chooses, over
	// sectionDefaults. A list rather than a map, as plex.preferences is,
	// because viper lowercases map keys and Plex's are case sensitive. The
	// analysis settings are fixed and refused here.
	Preferences []Preference `mapstructure:"preferences"`
	// Native makes the library one Plex scans and matches itself, with
	// one of its built-in agents: Provider is the agent's identifier
	// (tv.plex.agents.nfo.music), not a provider's root. cluster-plex
	// creates the section and keeps its name, agent and preferences, and
	// owns nothing in it: the projection writes no row there, the seeder
	// seeds no file and the scan route leaves its scans to Plex, and the
	// analysis settings are Plex's to keep. It is how a music library
	// (type "artist") is made: PMS takes a custom provider for movies and
	// shows alone, so clustarr's artists, albums and audiobooks reach Plex
	// as files and the NFO files clustarr writes beside them (clustarr's
	// 2026-12-03 parity audit).
	Native bool `mapstructure:"native"`
}

// Preference is one library setting, by Plex's id for it.
type Preference struct {
	Name  string `mapstructure:"name"`
	Value string `mapstructure:"value"`
}

// Config is what the provisioner reconciles.
type Config struct {
	Providers []ProviderRef
	Libraries []Library
}

// Result is how far a run got.
type Result string

const (
	Converged Result = "converged"
	Pending   Result = "pending"
	Errored   Result = "error"
)

var scanners = map[string]string{"movie": "Plex Movie", "show": "Plex TV Series", "artist": "Plex Music"}

// projectedTypes are the section types the projection writes: a library
// of another type is native or nothing.
var projectedTypes = map[string]bool{"movie": true, "show": true}

// builtInAgent reports one of Plex's own agents, which a native library
// names: never a custom provider's, which Plex numbers under
// tv.plex.agents.custom.
func builtInAgent(id string) bool {
	return strings.HasPrefix(id, "tv.plex.agents.") && !strings.HasPrefix(id, "tv.plex.agents.custom.")
}

// Validate checks what can be checked without asking anyone.
func (c Config) Validate() error {
	var errs []error
	for _, p := range c.Providers {
		u, err := url.Parse(p.URI)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("metadata provider %q: not an absolute http(s) URL", p.URI))
		}
	}
	seen := map[string]bool{}
	for _, l := range c.Libraries {
		seen[l.Name] = true
	}
	for _, l := range c.Libraries {
		for _, f := range l.FormerNames {
			switch {
			case f == "":
				errs = append(errs, fmt.Errorf("library %q: empty former name", l.Name))
			case seen[f]:
				errs = append(errs, fmt.Errorf("library %q: former name %q is a library's name or another former name", l.Name, f))
			}
			seen[f] = true
		}
	}
	seen = map[string]bool{}
	for _, l := range c.Libraries {
		switch {
		case l.Name == "":
			errs = append(errs, errors.New("library: missing name"))
		case seen[l.Name]:
			errs = append(errs, fmt.Errorf("library %q: declared twice", l.Name))
		}
		seen[l.Name] = true
		_, scanned := scanners[l.Type]
		switch {
		case l.Native && !scanned:
			errs = append(errs, fmt.Errorf("library %q: type %q is not movie, show or artist", l.Name, l.Type))
		case !l.Native && !projectedTypes[l.Type]:
			errs = append(errs, fmt.Errorf("library %q: type %q is not movie or show (an artist library is native)", l.Name, l.Type))
		}
		switch {
		case l.Provider == "":
			errs = append(errs, fmt.Errorf("library %q: missing provider", l.Name))
		case l.Native && !builtInAgent(l.Provider):
			errs = append(errs, fmt.Errorf("library %q: a native library's provider is one of Plex's built-in agents (tv.plex.agents.*), not %q", l.Name, l.Provider))
		}
		if len(l.Locations) == 0 {
			errs = append(errs, fmt.Errorf("library %q: no locations", l.Name))
		}
		for _, loc := range l.Locations {
			if !path.IsAbs(loc) {
				errs = append(errs, fmt.Errorf("library %q: location %q is not absolute", l.Name, loc))
			}
		}
		for _, pref := range l.Preferences {
			switch _, fixed := analysisSettings[pref.Name]; {
			case pref.Name == "":
				errs = append(errs, fmt.Errorf("library %q: a preference is missing its name", l.Name))
			case fixed && !l.Native:
				errs = append(errs, fmt.Errorf("library %q: preference %q is fixed: clustarr probes and detects, so Plex analyses nothing itself", l.Name, pref.Name))
			}
		}
	}
	return errors.Join(errs...)
}

// ProviderFor is the provider of the first projected library of a section
// type, or "".
func (c Config) ProviderFor(sectionType string) string {
	for _, l := range c.Libraries {
		if l.Type == sectionType && !l.Native {
			return l.Provider
		}
	}
	return ""
}

// LibraryNames are the projected libraries' names: the only ones the
// seeder writes into (ADR 0006). A native library is not one.
func (c Config) LibraryNames() []string {
	var out []string
	for _, l := range c.Libraries {
		if l.Native {
			continue
		}
		out = append(out, l.Name)
	}
	return out
}

// LibraryTitles are every title a projected library has or had: each
// name, then its former names. The seeder writes into a library under any
// of them, so a file seeds before the rename as after it.
func (c Config) LibraryTitles() []string {
	var out []string
	for _, l := range c.Libraries {
		if l.Native {
			continue
		}
		out = append(out, l.Name)
		out = append(out, l.FormerNames...)
	}
	return out
}

// SectionsTitled are the sections a library title names: those titled
// title; else, when title is a configured library's name or one of its
// former names, the sections of that library's type under any of its
// names. So a resource that names a library by the title it had before a
// rename still finds it, and one that names the new title finds a library
// not renamed yet. More than one answer is the caller's ambiguity.
func (c Config) SectionsTitled(sections []plexapi.Section, title string) []plexapi.Section {
	var out []plexapi.Section
	for _, s := range sections {
		if s.Title == title {
			out = append(out, s)
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, l := range c.Libraries {
		if l.Name != title && !slices.Contains(l.FormerNames, title) {
			continue
		}
		for _, s := range sections {
			if s.Type == l.Type && (s.Title == l.Name || slices.Contains(l.FormerNames, s.Title)) {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Provisioner reconciles Config into one Plex.
type Provisioner struct {
	PMS *plexapi.Client
	// HTTP fetches provider roots; nil is a client with a 30 s timeout.
	HTTP   *http.Client
	Config Config
	Logger *slog.Logger
	// Drift is told, each run, whether each library is on another agent.
	Drift func(library string, drifted bool)

	mu      sync.Mutex
	keys    map[string]string
	outcome Outcome
}

// Outcome is what the last run made of each provider and library: the
// answer to a declaration (ADR-0032) is built from it.
type Outcome struct {
	// Refused are the providers Plex did not take, by URI, with its reason.
	Refused map[string]error
	// Failed are the libraries not applied, by name, with the reason.
	Failed map[string]error
	// Drifted are the libraries left on another agent.
	Drifted map[string]bool
}

// Outcome is the last run's.
func (p *Provisioner) Outcome() Outcome {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Outcome{Refused: maps.Clone(p.outcome.Refused), Failed: maps.Clone(p.outcome.Failed), Drifted: maps.Clone(p.outcome.Drifted)}
}

func (p *Provisioner) fail(lib string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outcome.Failed[lib] = err
}

// Keys is each projected library's section key, as Plex numbers them,
// from the last run that listed the sections; nil before one. The
// projection (pkg/plexproject) owns sections by these ids, never by name,
// so a renamed library keeps working.
func (p *Provisioner) Keys() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.keys == nil {
		return nil
	}
	out := make(map[string]string, len(p.keys))
	for k, v := range p.keys {
		out[k] = v
	}
	return out
}

// recordKeys keeps each library's section key, but for a library whose
// sections conflict: which of them is the library is a person's to say.
func (p *Provisioner) recordKeys(sections []plexapi.Section, conflicted map[string]bool) {
	keys := map[string]string{}
	for _, lib := range p.Config.Libraries {
		if conflicted[lib.Name] || lib.Native {
			continue
		}
		for _, s := range sections {
			if s.Title == lib.Name {
				keys[lib.Name] = s.Key
				break
			}
		}
	}
	p.mu.Lock()
	p.keys = keys
	p.mu.Unlock()
}

// Run makes one idempotent pass. Pending means a provider root did not
// answer yet, so its libraries were skipped; the caller retries sooner.
func (p *Provisioner) Run(ctx context.Context) (Result, error) {
	if p.Logger == nil {
		var zero Result
		return zero, errNoLogger
	}
	log := p.Logger
	pending := false
	p.mu.Lock()
	p.outcome = Outcome{Refused: map[string]error{}, Failed: map[string]error{}, Drifted: map[string]bool{}}
	p.mu.Unlock()
	var errs []error

	roots := map[string]Root{}  // identifier -> root
	uris := map[string]string{} // identifier -> uri
	for _, ref := range p.Config.Providers {
		root, err := FetchRoot(ctx, p.HTTP, ref.URI)
		if err != nil {
			log.Info("metadata provider not answering yet", "uri", ref.URI, "err", err)
			pending = true
			continue
		}
		roots[root.Identifier] = root
		uris[root.Identifier] = ref.URI
	}

	providers, err := p.PMS.Providers(ctx)
	if err != nil {
		return Errored, err
	}
	for ident, uri := range uris {
		i := slices.IndexFunc(providers, func(pr plexapi.Provider) bool { return pr.Identifier == ident })
		switch {
		case i < 0:
			if err := p.PMS.AddProvider(ctx, uri); err != nil && !errors.Is(err, plexapi.ErrConflict) {
				// Refused (PMS takes no provider of a type it does not
				// support): the other providers and their libraries go on.
				p.refuse(log, ident, uri, roots, err)
				errs = append(errs, fmt.Errorf("metadata provider %q: %w", uri, err))
				continue
			}
			log.Info("registered metadata provider", "identifier", ident, "uri", uri)
		case providers[i].URI != uri:
			if err := p.PMS.UpdateProvider(ctx, providers[i].ID, uri); err != nil {
				p.refuse(log, ident, uri, roots, err)
				errs = append(errs, fmt.Errorf("metadata provider %q: %w", uri, err))
				continue
			}
			log.Info("moved metadata provider", "identifier", ident, "uri", uri)
		}
	}

	groups, err := p.ensureGroups(ctx, roots)
	if err != nil {
		return Errored, err
	}

	sections, err := p.PMS.Sections(ctx)
	if err != nil {
		return Errored, err
	}
	var ensured []Library
	conflicted := map[string]bool{}
	for _, lib := range p.Config.Libraries {
		if lib.Native {
			// A built-in agent's group is Plex's own, never created.
			group, ok := groups[lib.Provider]
			if !ok {
				err := fmt.Errorf("library %q: Plex has no agent %q", lib.Name, lib.Provider)
				p.fail(lib.Name, err)
				errs = append(errs, err)
				continue
			}
			ok, err := p.ensureLibrary(ctx, log, lib, group, sections)
			switch {
			case err != nil:
				p.fail(lib.Name, err)
				errs = append(errs, err)
			case ok:
				ensured = append(ensured, lib)
			default:
				p.fail(lib.Name, errConflicted)
				conflicted[lib.Name] = true
			}
			continue
		}
		if _, ok := roots[lib.Provider]; !ok {
			if pending {
				p.fail(lib.Name, errProviderPending)
				continue // its root may be the one not answering yet
			}
			err := fmt.Errorf("library %q: no configured provider declares %q", lib.Name, lib.Provider)
			p.fail(lib.Name, err)
			errs = append(errs, err)
			continue
		}
		ok, err := p.ensureLibrary(ctx, log, lib, groups[lib.Provider], sections)
		if err != nil {
			p.fail(lib.Name, err)
			errs = append(errs, err)
			continue
		}
		if ok {
			ensured = append(ensured, lib)
		} else {
			p.fail(lib.Name, errConflicted)
			conflicted[lib.Name] = true
		}
	}
	if len(ensured) > 0 {
		// Listed again: a library created above has a key only now.
		if sections, err = p.PMS.Sections(ctx); err != nil {
			return Errored, err
		}
		for _, lib := range ensured {
			if err := p.ensureSectionSettings(ctx, log, lib, sections); err != nil {
				p.fail(lib.Name, err)
				errs = append(errs, err)
			}
		}
	}
	p.recordKeys(sections, conflicted)
	if err := errors.Join(errs...); err != nil {
		return Errored, err
	}
	if pending {
		return Pending, nil
	}
	return Converged, nil
}

// ensureGroups creates an agent for every resolved provider that has none,
// and returns each provider's group id. A group an operator combined with
// other providers is used as it is.
func (p *Provisioner) ensureGroups(ctx context.Context, roots map[string]Root) (map[string]int, error) {
	groups, err := p.PMS.Groups(ctx)
	if err != nil {
		return nil, err
	}
	created := false
	for ident, root := range roots {
		if slices.ContainsFunc(groups, func(g plexapi.Group) bool { return g.PrimaryIdentifier == ident }) {
			continue
		}
		title := root.Title
		if title == "" {
			title = ident
		}
		if err := p.PMS.AddGroup(ctx, title, ident); err != nil {
			return nil, err
		}
		created = true
	}
	if created {
		if groups, err = p.PMS.Groups(ctx); err != nil {
			return nil, err
		}
	}
	out := map[string]int{}
	for _, g := range groups {
		if _, ok := out[g.PrimaryIdentifier]; !ok {
			out[g.PrimaryIdentifier] = g.ID
		}
	}
	return out, nil
}

// ensureLibrary creates the library, renames a section still under one of
// its former names, or moves it onto its agent. It reports false, with no
// error, for a library whose sections conflict: nothing of it is written.
func (p *Provisioner) ensureLibrary(ctx context.Context, log *slog.Logger, lib Library, groupID int, sections []plexapi.Section) (bool, error) {
	language := lib.Language
	if language == "" {
		language = "en-US"
	}
	i, former := match(lib, sections)
	switch {
	case i >= 0 && len(former) > 0:
		log.Warn("a library of the configured name exists beside one under a former name; neither is changed: rename or delete one in Plex",
			"library", lib.Name, "key", sections[i].Key, "former", sections[former[0]].Title, "formerKey", sections[former[0]].Key)
		p.drift(lib.Name, true)
		return false, nil
	case len(former) > 1:
		log.Warn("more than one library is under the library's former names; none is renamed: rename or delete all but one in Plex",
			"library", lib.Name, "first", sections[former[0]].Title, "second", sections[former[1]].Title)
		p.drift(lib.Name, true)
		return false, nil
	case len(former) == 1:
		// Renamed in place, never created beside it. The group is sent
		// only for the agent it belongs to.
		i = former[0]
		s := sections[i]
		group := 0
		if s.Agent == lib.Provider {
			group = groupID
		}
		if err := p.PMS.RenameSection(ctx, s, lib.Name, group); err != nil {
			return false, fmt.Errorf("library %q: rename from %q: %w", lib.Name, s.Title, err)
		}
		log.Info("renamed library", "library", lib.Name, "from", s.Title, "key", s.Key)
		// The rest of this run reads the section under its new title.
		sections[i].Title = lib.Name
	}
	if i < 0 {
		err := p.PMS.CreateSection(ctx, plexapi.NewSection{
			Name: lib.Name, Type: lib.Type, Agent: lib.Provider,
			Scanner: scanners[lib.Type], Language: language, GroupID: groupID, Locations: lib.Locations,
		})
		if err != nil {
			return false, fmt.Errorf("library %q: create: %w", lib.Name, err)
		}
		log.Info("created library", "library", lib.Name, "agent", lib.Provider)
		p.drift(lib.Name, false)
		return true, nil
	}
	s := sections[i]
	if !sameLocations(s.Location, lib.Locations) {
		log.Warn("library locations differ from the configuration; left as they are",
			"library", lib.Name, "configured", lib.Locations)
	}
	if s.Agent == lib.Provider {
		p.drift(lib.Name, false)
		return true, nil
	}
	if !lib.SwitchAgent {
		log.Warn("library is on another agent; set switchAgent to move it",
			"library", lib.Name, "agent", s.Agent, "configured", lib.Provider)
		p.drift(lib.Name, true)
		return true, nil
	}
	if err := p.PMS.SetSectionAgent(ctx, s.Key, lib.Provider, groupID); err != nil {
		p.drift(lib.Name, true)
		return false, fmt.Errorf("library %q: switch agent: %w", lib.Name, err)
	}
	// A new agent otherwise applies only to items added from now on.
	if err := p.PMS.RefreshSection(ctx, s.Key, "", true); err != nil {
		return false, fmt.Errorf("library %q: refresh after switching agent: %w", lib.Name, err)
	}
	log.Info("moved library onto its configured agent", "library", lib.Name, "from", s.Agent, "to", lib.Provider)
	p.drift(lib.Name, false)
	return true, nil
}

// analysisSettings are the section settings for a library's own analysis
// of its media: preview thumbnails, intro, credits and ad detection, voice
// activity and loudness. clustarr probes and detects, so each is off but
// intro and credits detection, which stay on: Plex serves a library's skip
// markers -- clustarr's, seeded into its database (ADR 0006) -- only while
// that library's switch for the kind is on. From 2026-10-01 both were off
// and Plex served none of the 15,077 seeded markers (talos, 2026-10-20).
// Plex detects nothing itself all the same: the server-wide
// GenerateIntroMarkerBehavior and GenerateCreditsMarkerBehavior are "never"
// (prefs.Required), and they decide whether detection ever runs. A section
// without one of these settings (a movie library has no intro detection)
// is not sent it.
var analysisSettings = map[string]string{
	"enableBIFGeneration":           "0",
	"enableIntroMarkerGeneration":   "1",
	"enableCreditsMarkerGeneration": "1",
	"enableAdMarkerGeneration":      "0",
	"enableVoiceActivityGeneration": "0",
	"enableLoudnessAnalysis":        "0",
}

// sectionDefaults are the library settings cluster-plex chooses where
// Plex's default is wrong for a clustarr library, and which a library's
// Preferences may override. A section without one of them is not sent it.
var sectionDefaults = map[string]string{
	// "Use season titles when available", shows only. Off, as Plex ships
	// it, PMS discards the season title its agent gives on every refresh:
	// clustarr's provider has sent TheTVDB's season names since 2026-10-21
	// ("Book 1: Water") and every season on talos still read "Season N"
	// until this was turned on (owner, 2026-10-28). An item takes its
	// names at its next refresh.
	"useSeasonTitles": "1",
}

// ensureSectionSettings writes the library's settings that are not as
// wanted yet, and nothing when all are: sectionDefaults, then the
// library's own Preferences, then analysisSettings, which nothing
// overrides. A native library is not sent analysisSettings: Plex analyses
// its files, which clustarr neither probes into it nor seeds.
func (p *Provisioner) ensureSectionSettings(ctx context.Context, log *slog.Logger, lib Library, sections []plexapi.Section) error {
	i := slices.IndexFunc(sections, func(s plexapi.Section) bool { return s.Title == lib.Name })
	if i < 0 {
		return nil
	}
	key := sections[i].Key
	have, err := p.PMS.SectionPrefs(ctx, key)
	if err != nil {
		return fmt.Errorf("library %q: read settings: %w", lib.Name, err)
	}
	for _, pref := range lib.Preferences {
		if _, ok := have[pref.Name]; !ok {
			log.Warn("library has no such setting", "library", lib.Name, "preference", pref.Name)
		}
	}
	set := p.wantedSettings(lib, have)
	if len(set) == 0 {
		return nil
	}
	if err := p.PMS.SetSectionPrefs(ctx, key, set); err != nil {
		return fmt.Errorf("library %q: set settings: %w", lib.Name, err)
	}
	log.Info("set the library's settings", "library", lib.Name, "settings", set)
	return nil
}

// wantedSettings are the section's settings not as wanted yet, given what
// it has: sectionDefaults, then the library's own Preferences, then
// analysisSettings, which nothing overrides. A setting the section does
// not have is never sent.
func (p *Provisioner) wantedSettings(lib Library, have map[string]string) map[string]string {
	wanted := maps.Clone(sectionDefaults)
	for _, pref := range lib.Preferences {
		if _, ok := have[pref.Name]; ok {
			wanted[pref.Name] = boolish(pref.Value)
		}
	}
	if !lib.Native {
		maps.Copy(wanted, analysisSettings)
	}
	set := map[string]string{}
	for pref, want := range wanted {
		if v, ok := have[pref]; ok && boolish(v) != want {
			set[pref] = want
		}
	}
	return set
}

// boolish reads PMS's "true" and "false" as the "1" and "0" it is sent.
func boolish(v string) string {
	switch v {
	case "true":
		return "1"
	case "false":
		return "0"
	}
	return v
}

func (p *Provisioner) drift(lib string, drifted bool) {
	p.mu.Lock()
	if p.outcome.Drifted != nil {
		p.outcome.Drifted[lib] = drifted
	}
	p.mu.Unlock()
	if p.Drift != nil {
		p.Drift(lib, drifted)
	}
}

// refuse records a provider Plex did not take, and drops its root so no
// library is made on its agent this run.
func (p *Provisioner) refuse(log *slog.Logger, ident, uri string, roots map[string]Root, err error) {
	log.Warn("Plex refused a metadata provider; its libraries wait", "identifier", ident, "uri", uri, "err", err)
	delete(roots, ident)
	p.mu.Lock()
	p.outcome.Refused[uri] = err
	p.mu.Unlock()
}

// The reasons a library is not applied beside Plex's own errors.
var (
	errConflicted      = errors.New("more than one section claims the library (its title and a former one): rename or delete one in Plex")
	errProviderPending = errors.New("its metadata provider is not answering yet")
)

// match is the section titled as the library, or -1, and the sections of
// its type under one of its former names.
func match(lib Library, sections []plexapi.Section) (int, []int) {
	i := slices.IndexFunc(sections, func(s plexapi.Section) bool { return s.Title == lib.Name })
	var former []int
	for j, s := range sections {
		if s.Type == lib.Type && slices.Contains(lib.FormerNames, s.Title) {
			former = append(former, j)
		}
	}
	return i, former
}

func sameLocations(have []plexapi.Location, want []string) bool {
	got := make([]string, 0, len(have))
	for _, l := range have {
		got = append(got, l.Path)
	}
	w := append([]string(nil), want...)
	slices.Sort(got)
	slices.Sort(w)
	return slices.Equal(got, w)
}
