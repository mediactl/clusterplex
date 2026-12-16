package provision

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// Plan is what Run would do with the configuration, one line a change,
// read from Plex and written nowhere (ADR-0032's paused declaration). A
// provider root is fetched, as Run fetches it, to learn its identifier.
func (p *Provisioner) Plan(ctx context.Context) ([]string, error) {
	var plan []string
	providers, err := p.PMS.Providers(ctx)
	if err != nil {
		return nil, err
	}
	roots := map[string]bool{} // identifiers that answered
	for _, ref := range p.Config.Providers {
		root, err := FetchRoot(ctx, p.HTTP, ref.URI)
		if err != nil {
			plan = append(plan, fmt.Sprintf("metadata provider %s does not answer: its libraries wait", ref.URI))
			continue
		}
		roots[root.Identifier] = true
		i := slices.IndexFunc(providers, func(pr plexapi.Provider) bool { return pr.Identifier == root.Identifier })
		switch {
		case i < 0:
			plan = append(plan, fmt.Sprintf("register metadata provider %s (%s)", ref.URI, root.Identifier))
		case providers[i].URI != ref.URI:
			plan = append(plan, fmt.Sprintf("move metadata provider %s from %s to %s", root.Identifier, providers[i].URI, ref.URI))
		}
	}
	sections, err := p.PMS.Sections(ctx)
	if err != nil {
		return nil, err
	}
	for _, lib := range p.Config.Libraries {
		if !lib.Native && !roots[lib.Provider] {
			plan = append(plan, fmt.Sprintf("library %q waits: no answering provider declares %s", lib.Name, lib.Provider))
			continue
		}
		lines, err := p.planLibrary(ctx, lib, sections)
		if err != nil {
			return nil, err
		}
		plan = append(plan, lines...)
	}
	return plan, nil
}

// planLibrary is ensureLibrary's and ensureSectionSettings' work as lines.
func (p *Provisioner) planLibrary(ctx context.Context, lib Library, sections []plexapi.Section) ([]string, error) {
	i, former := match(lib, sections)
	switch {
	case i >= 0 && len(former) > 0:
		return []string{fmt.Sprintf("library %q: section %s and section %s (%q) both claim it; nothing is changed until one is renamed or deleted in Plex",
			lib.Name, sections[i].Key, sections[former[0]].Key, sections[former[0]].Title)}, nil
	case len(former) > 1:
		return []string{fmt.Sprintf("library %q: sections %s and %s are both under former names; nothing is changed until one is renamed or deleted in Plex",
			lib.Name, sections[former[0]].Key, sections[former[1]].Key)}, nil
	case i < 0 && len(former) == 0:
		return []string{fmt.Sprintf("create library %q (%s on %s, folders %s)", lib.Name, lib.Type, lib.Provider, strings.Join(lib.Locations, ", "))}, nil
	}
	var lines []string
	if i < 0 {
		i = former[0]
		lines = append(lines, fmt.Sprintf("rename section %s from %q to %q", sections[i].Key, sections[i].Title, lib.Name))
	} else {
		lines = append(lines, fmt.Sprintf("adopt library %q (section %s)", lib.Name, sections[i].Key))
	}
	s := sections[i]
	if !sameLocations(s.Location, lib.Locations) {
		have := make([]string, 0, len(s.Location))
		for _, l := range s.Location {
			have = append(have, l.Path)
		}
		lines = append(lines, fmt.Sprintf("section %s's folders are %s, declared %s: left as they are",
			s.Key, strings.Join(have, ", "), strings.Join(lib.Locations, ", ")))
	}
	switch {
	case s.Agent == lib.Provider:
	case lib.SwitchAgent:
		lines = append(lines, fmt.Sprintf("MOVE section %s from agent %s to %s and refresh every item in it", s.Key, s.Agent, lib.Provider))
	default:
		lines = append(lines, fmt.Sprintf("section %s is on agent %s, declared %s: left there (switchAgent is off)", s.Key, s.Agent, lib.Provider))
	}
	have, err := p.PMS.SectionPrefs(ctx, s.Key)
	if err != nil {
		return nil, fmt.Errorf("library %q: read settings: %w", lib.Name, err)
	}
	set := p.wantedSettings(lib, have)
	if len(set) > 0 {
		var kv []string
		for _, k := range slices.Sorted(maps.Keys(set)) {
			kv = append(kv, k+"="+set[k])
		}
		lines = append(lines, fmt.Sprintf("set section %s's settings %s", s.Key, strings.Join(kv, ", ")))
	}
	return lines, nil
}
