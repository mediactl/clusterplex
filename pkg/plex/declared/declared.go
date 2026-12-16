// Package declared is a Plex server's declaration from clustarr (its
// ADR-0032): the server's preferences, the metadata providers and the
// libraries, put whole to /api/v1/config. It is the document, its checks,
// its conversion into what the provisioner and the preferences take, and
// its copy on the config volume every pod reads. A stored declaration
// replaces the chart's values for those keys wholesale, never key by key.
package declared

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	plexprefs "github.com/mediactl/clusterplex/pkg/plex/prefs"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
)

// ErrInvalid is a declaration nothing of which is applied; the error says
// what is wrong with it.
var ErrInvalid = errors.New("declared: invalid")

// ErrUnmapped is a library folder no path mapping covers.
var ErrUnmapped = errors.New("declared: no path mapping covers the folder")

// Preference is one of Plex's settings by its id.
type Preference struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Provider is a metadata provider by its root's address.
type Provider struct {
	URI string `json:"uri"`
}

// Library is one library as the sender declares it: its locations are the
// sender's paths, mapped here.
type Library struct {
	Name        string       `json:"name"`
	FormerNames []string     `json:"formerNames,omitempty"`
	Type        string       `json:"type"`
	Provider    string       `json:"provider"`
	Language    string       `json:"language"`
	Locations   []string     `json:"locations"`
	SwitchAgent bool         `json:"switchAgent,omitempty"`
	Native      bool         `json:"native,omitempty"`
	Preferences []Preference `json:"preferences,omitempty"`
}

// Declaration is the document put to /api/v1/config.
type Declaration struct {
	Hash        string       `json:"hash"`
	Release     bool         `json:"release,omitempty"`
	Preferences []Preference `json:"preferences"`
	Providers   []Provider   `json:"providers"`
	Libraries   []Library    `json:"libraries"`
}

// Prefs is the declaration's preferences by name.
func (d Declaration) Prefs() map[string]string {
	out := make(map[string]string, len(d.Preferences))
	for _, p := range d.Preferences {
		out[p.Name] = p.Value
	}
	return out
}

// Provision is the declaration as the provisioner takes it, each folder
// mapped to where Plex sees it. A folder no mapping covers fails its
// library: the error names each.
func (d Declaration) Provision(m clustarrwatch.Mapper) (plexprovision.Config, error) {
	var cfg plexprovision.Config
	var errs []error
	for _, p := range d.Providers {
		cfg.Providers = append(cfg.Providers, plexprovision.ProviderRef{URI: p.URI})
	}
	for _, l := range d.Libraries {
		lib := plexprovision.Library{
			Name: l.Name, Type: l.Type, Provider: l.Provider, Language: l.Language,
			FormerNames: slices.Clone(l.FormerNames), SwitchAgent: l.SwitchAgent, Native: l.Native,
		}
		for _, loc := range l.Locations {
			mapped, ok := m.Map(loc)
			if !ok {
				errs = append(errs, fmt.Errorf("%w: library %q: %s", ErrUnmapped, l.Name, loc))
				continue
			}
			lib.Locations = append(lib.Locations, mapped)
		}
		for _, p := range l.Preferences {
			lib.Preferences = append(lib.Preferences, plexprovision.Preference{Name: p.Name, Value: p.Value})
		}
		cfg.Libraries = append(cfg.Libraries, lib)
	}
	return cfg, errors.Join(errs...)
}

// Validate checks what can be checked without asking anyone: the
// preferences as the values' are checked (none cluster-plex forces), the
// libraries as the provisioner checks them, every folder mapped.
func (d Declaration) Validate(m clustarrwatch.Mapper) error {
	if d.Release {
		if len(d.Preferences)+len(d.Providers)+len(d.Libraries) > 0 {
			return fmt.Errorf("%w: a release declares nothing", ErrInvalid)
		}
		return nil
	}
	var errs []error
	seen := map[string]bool{}
	for _, p := range d.Preferences {
		if seen[p.Name] {
			errs = append(errs, fmt.Errorf("preference %q is declared twice", p.Name))
		}
		seen[p.Name] = true
	}
	if err := plexprefs.Validate(d.Prefs()); err != nil {
		errs = append(errs, err)
	}
	cfg, err := d.Provision(m)
	if err != nil {
		errs = append(errs, err)
	}
	if err := cfg.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// Stored is the declaration as it is kept: Released are the preferences
// an earlier declaration set and none since has, which every pod returns
// to Plex's default.
type Stored struct {
	Declaration
	Released []string `json:"released,omitempty"`
}

// Store is the declaration's file on the config volume, which every pod
// mounts.
type Store struct{ Path string }

// Load answers the stored declaration, and false when there is none.
func (s Store) Load() (Stored, bool, error) {
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return Stored{}, false, nil
	}
	if err != nil {
		return Stored{}, false, err
	}
	var st Stored
	if err := json.Unmarshal(b, &st); err != nil {
		return Stored{}, false, fmt.Errorf("the stored declaration %s: %w", s.Path, err)
	}
	return st, true, nil
}

// Save keeps d in place of prev, which is the zero Stored when there was
// none: a preference prev declared and d does not is released. The file is
// replaced whole, never written in place.
func (s Store) Save(prev Stored, d Declaration) (Stored, error) {
	now := d.Prefs()
	released := map[string]bool{}
	for _, name := range prev.Released {
		released[name] = true
	}
	for name := range prev.Prefs() {
		released[name] = true
	}
	for name := range now {
		delete(released, name)
	}
	st := Stored{Declaration: d, Released: slices.Sorted(maps.Keys(released))}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return Stored{}, err
	}
	if err := writeFile(s.Path, b); err != nil {
		return Stored{}, err
	}
	return st, nil
}

// Remove forgets the declaration: the values apply again.
func (s Store) Remove() error {
	if err := os.Remove(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// writeFile replaces path with b: a temporary file beside it, synced, then
// renamed over it, then the directory synced.
func writeFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
