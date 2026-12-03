package users_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

const (
	machine  = "mach1"
	srvName  = "talos"
	tvToken  = "owner-token"
	clientID = "cluster-plex-test"
)

// tvSection is a section plex.tv lists for the server, as
// GET /api/servers/{machineId} answers it.
type tvSection struct {
	ID         int
	Key, Title string
	Type       string
}

type tvShare struct {
	ID       int
	Machine  string
	Pending  bool
	LastSeen int64
}

// tvUser is a row of GET /api/users (python-plexapi's MyPlexUser attributes).
type tvUser struct {
	ID                      int
	Username, Email, Title  string
	Home                    bool
	Sync, Camera, Channels  bool
	Movies, Television, Mus string
	Shares                  []tvShare
}

// tvInvite is a row of GET /api/invites/requested (MyPlexInvite).
type tvInvite struct {
	ID                int
	Email, Username   string
	Server            string // the <Server name>
	Friend, Home, Srv bool
}

// request is what the fake plex.tv saw.
type request struct {
	Method, Path string
	Query        url.Values
	Body         string
}

// fakeTV is an httptest plex.tv: it answers from what a test sets and
// records every request. It checks the headers every call carries.
type fakeTV struct {
	t        *testing.T
	mu       sync.Mutex
	users    []tvUser
	invites  []tvInvite
	sections []tvSection
	// held are the section ids a share holds, by share id.
	held map[int][]int
	// owner is GET /api/v2/user's username.
	owner string
	// fail makes "METHOD PATH" answer with a status.
	fail map[string]int
	// postAddsInvite makes an invite POST show up as a pending invite.
	postAddsInvite bool
	reqs           []request
	srv            *httptest.Server
}

func newFakeTV(t *testing.T) *fakeTV {
	t.Helper()
	f := &fakeTV{
		t: t, held: map[int][]int{}, fail: map[string]int{}, owner: "owner",
		sections: []tvSection{
			{10, "1", "Movies", "movie"},
			{11, "2", "TV", "show"},
			{12, "3", "Music", "artist"},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTV) writes() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []request
	for _, r := range f.reqs {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeTV) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

func (f *fakeTV) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = nil
}

func (f *fakeTV) setFail(methodPath string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[methodPath] = status
}

func b01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func (f *fakeTV) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, request{r.Method, r.URL.Path, r.URL.Query(), string(body)})
	require.Equal(f.t, tvToken, r.Header.Get("X-Plex-Token"))
	require.Equal(f.t, clientID, r.Header.Get("X-Plex-Client-Identifier"))
	require.Equal(f.t, "cluster-plex", r.Header.Get("X-Plex-Product"))
	if code := f.fail[r.Method+" "+r.URL.Path]; code != 0 {
		http.Error(w, "refused", code)
		return
	}
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/api/users":
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><MediaContainer friendlyName="myPlex" identifier="com.plexapp.plugins.myplex" size="1">`)
		for _, u := range f.users {
			fmt.Fprintf(&b, `<User id="%d" title="%s" username="%s" email="%s" recommendationsPlaylistId="" thumb="https://plex.tv/users/x/avatar" protected="0" home="%s" allowSync="%s" allowCameraUpload="%s" allowChannels="%s" allowSubtitleAdmin="0" filterAll="" filterMovies="%s" filterMusic="%s" filterPhotos="" filterTelevision="%s" restricted="0">`,
				u.ID, u.Title, u.Username, u.Email, b01(u.Home), b01(u.Sync), b01(u.Camera), b01(u.Channels), u.Movies, u.Mus, u.Television)
			for _, s := range u.Shares {
				fmt.Fprintf(&b, `<Server id="%d" serverId="99" machineIdentifier="%s" name="x" lastSeenAt="%d" numLibraries="2" allLibraries="0" owned="1" pending="%s"/>`, s.ID, s.Machine, s.LastSeen, b01(s.Pending))
			}
			b.WriteString(`</User>`)
		}
		b.WriteString(`</MediaContainer>`)
		_, _ = io.WriteString(w, b.String())
	case r.Method == http.MethodGet && p == "/api/invites/requested":
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><MediaContainer friendlyName="myPlex" size="1">`)
		for _, i := range f.invites {
			fmt.Fprintf(&b, `<Invite id="%d" createdAt="1764676800" friend="%s" home="%s" server="%s" username="%s" email="%s" thumb="" friendlyName="">`, i.ID, b01(i.Friend), b01(i.Home), b01(i.Srv), i.Username, i.Email)
			if i.Server != "" {
				fmt.Fprintf(&b, `<Server name="%s" numLibraries="2"/>`, i.Server)
			}
			b.WriteString(`</Invite>`)
		}
		b.WriteString(`</MediaContainer>`)
		_, _ = io.WriteString(w, b.String())
	case r.Method == http.MethodGet && p == "/api/servers/"+machine:
		var b strings.Builder
		fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?><MediaContainer size="1"><Server name="%s" machineIdentifier="%s">`, srvName, machine)
		for _, s := range f.sections {
			fmt.Fprintf(&b, `<Section id="%d" key="%s" type="%s" title="%s"/>`, s.ID, s.Key, s.Type, s.Title)
		}
		b.WriteString(`</Server></MediaContainer>`)
		_, _ = io.WriteString(w, b.String())
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/servers/"+machine+"/shared_servers/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(p, "/api/servers/"+machine+"/shared_servers/"))
		var b strings.Builder
		fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?><MediaContainer size="1"><SharedServer id="%d" name="%s" machineIdentifier="%s">`, id, srvName, machine)
		for _, s := range f.sections {
			shared := false
			for _, h := range f.held[id] {
				shared = shared || h == s.ID
			}
			fmt.Fprintf(&b, `<Section id="%d" key="%s" type="%s" title="%s" shared="%s"/>`, s.ID, s.Key, s.Type, s.Title, b01(shared))
		}
		b.WriteString(`</SharedServer></MediaContainer>`)
		_, _ = io.WriteString(w, b.String())
	case r.Method == http.MethodGet && p == "/api/v2/user":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"username": f.owner, "id": 1})
	case r.Method == http.MethodPost && p == "/api/servers/"+machine+"/shared_servers":
		if f.postAddsInvite {
			var in struct {
				Shared struct {
					Email string `json:"invited_email"`
				} `json:"shared_server"`
			}
			_ = json.Unmarshal(body, &in)
			f.invites = append(f.invites, tvInvite{ID: 500 + len(f.invites), Email: in.Shared.Email, Server: srvName, Friend: true, Srv: true})
		}
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/servers/"+machine+"/shared_servers/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(p, "/api/servers/"+machine+"/shared_servers/"))
		for i := range f.users {
			f.users[i].Shares = filterShares(f.users[i].Shares, id)
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/invites/requested/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(p, "/api/invites/requested/"))
		var keep []tvInvite
		for _, i := range f.invites {
			if i.ID != id {
				keep = append(keep, i)
			}
		}
		f.invites = keep
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPut:
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func filterShares(in []tvShare, id int) []tvShare {
	var out []tvShare
	for _, s := range in {
		if s.ID != id {
			out = append(out, s)
		}
	}
	return out
}

// fakePMS is this pod's Plex: its identity, sections and tag lists.
type fakePMS struct {
	t        *testing.T
	mu       sync.Mutex
	down     bool
	ratings  map[string][]string
	labels   map[string][]string
	sections []plexapi.Section
	srv      *httptest.Server
}

func newFakePMS(t *testing.T) *fakePMS {
	t.Helper()
	f := &fakePMS{
		t: t,
		sections: []plexapi.Section{
			{Key: "1", Type: "movie", Title: "Movies"},
			{Key: "2", Type: "show", Title: "TV"},
			{Key: "3", Type: "artist", Title: "Music"},
		},
		ratings: map[string][]string{"1": {"G", "PG", "PG-13", "R"}, "2": {"TV-14", "TV-MA", "TV-Y"}},
		labels:  map[string][]string{"1": {"kids"}, "2": {}, "3": {"live"}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePMS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	dirs := func(titles []string) {
		var d []map[string]any
		for i, t := range titles {
			d = append(d, map[string]any{"key": strconv.Itoa(i), "title": t})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Directory": d}})
	}
	p := r.URL.Path
	switch {
	case p == "/":
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"machineIdentifier": machine, "friendlyName": srvName}})
	case p == "/library/sections/all":
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Directory": f.sections}})
	case strings.HasPrefix(p, "/library/sections/") && strings.HasSuffix(p, "/contentRating"):
		key := strings.Split(p, "/")[3]
		for _, s := range f.sections {
			require.False(f.t, s.Key == key && s.Type == "artist", "music has no content ratings to ask")
		}
		dirs(f.ratings[key])
	case strings.HasPrefix(p, "/library/sections/") && strings.HasSuffix(p, "/label"):
		dirs(f.labels[strings.Split(p, "/")[3]])
	default:
		http.NotFound(w, r)
	}
}

func (f *fakePMS) client() *plexapi.Client { return &plexapi.Client{BaseURL: f.srv.URL} }
