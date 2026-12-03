package users

import (
	"context"
	"errors"
	"slices"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// Server is the Plex server shared.
type Server struct {
	MachineID string
	Name      string
}

// Library is one of the server's sections: PMS's key, title and type, the
// content ratings and labels its items carry, and the id plex.tv gives it
// (zero while plex.tv does not list it).
type Library struct {
	Key     string
	ID      int64
	Title   string
	Type    string
	Ratings []string
	Labels  []string
}

// PMS reads this pod's Plex.
type PMS struct{ API *plexapi.Client }

// Server is GET /: the machineIdentifier and the friendlyName.
func (p PMS) Server(ctx context.Context) (Server, error) {
	var out struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
			FriendlyName      string `json:"friendlyName"`
		} `json:"MediaContainer"`
	}
	if err := p.API.Get(ctx, "/", nil, &out); err != nil {
		return Server{}, err
	}
	if out.MediaContainer.MachineIdentifier == "" {
		return Server{}, errors.New("plex: / names no machineIdentifier")
	}
	return Server{MachineID: out.MediaContainer.MachineIdentifier, Name: out.MediaContainer.FriendlyName}, nil
}

// Catalog is every section with its ratings and labels: a movie or show
// section's /contentRating and /label, a music section's /label.
func (p PMS) Catalog(ctx context.Context) ([]Library, error) {
	secs, err := p.API.Sections(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Library, 0, len(secs))
	for _, s := range secs {
		lib := Library{Key: s.Key, Title: s.Title, Type: s.Type}
		switch s.Type {
		case "movie", "show":
			if lib.Ratings, err = p.titles(ctx, "/library/sections/"+s.Key+"/contentRating"); err != nil {
				return nil, err
			}
			fallthrough
		case "artist":
			if lib.Labels, err = p.titles(ctx, "/library/sections/"+s.Key+"/label"); err != nil {
				return nil, err
			}
		}
		out = append(out, lib)
	}
	return out, nil
}

// titles are a tag path's Directory titles, sorted.
func (p PMS) titles(ctx context.Context, path string) ([]string, error) {
	vals, err := p.API.TagValues(ctx, path)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v.Title != "" {
			out = append(out, v.Title)
		}
	}
	slices.Sort(out)
	return out, nil
}
