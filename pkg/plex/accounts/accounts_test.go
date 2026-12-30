package accounts_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

const serverToken = "the-servers-own-token"

// youngerKid is the filter plex.tv gave, as both filterMovies and
// filterTelevision, the member of the owner's Home under the Younger Kid
// restriction profile (read 2026-12-30): Plex's own list, as it wrote it.
const youngerKid = "contentRating=G%2CTV-G%2CTV-Y%2Cgb%2FUc%2Cgb%2FU%2CUK%3A+Uc%2CUK%3A+U%2Cde%2F0%2CFSK+0%2CAb+0+Jahren%2Cau%2FG%2Cca%2FG%2Cfr%2FTous+publics%2Cfr%2FU%2Cbr%2FL%2Cbr%2FLivre%2Cch%2F0%2Cnl%2FAL%2Ces%2FAPTA%2Cdk%2FA%2Ckr%2FA%2Cse%2FBtl%2CCSM+3%2CCSM+4%2CCSM+5%2C0%2C0%2B%2C2%2C3%2C4%2C5%2CUS%2FG%2CUS%2FTV-G%2CUS%2FTV-Y"

// youngerKidRatings are the ratings that list allows.
var youngerKidRatings = []string{
	"G", "TV-G", "TV-Y", "gb/Uc", "gb/U", "UK: Uc", "UK: U", "de/0", "FSK 0", "Ab 0 Jahren", "au/G", "ca/G", "fr/Tous publics", "fr/U",
	"br/L", "br/Livre", "ch/0", "nl/AL", "es/APTA", "dk/A", "kr/A", "se/Btl", "CSM 3", "CSM 4", "CSM 5", "0", "0+", "2", "3", "4", "5",
	"US/G", "US/TV-G", "US/TV-Y",
}

// plexTV answers the two lists as plex.tv does. The keys are those of the
// owner's server's lists (read 2026-12-30); every value is made up.
type plexTV struct {
	mu     sync.Mutex
	tokens []map[string]any
	users  []map[string]any
	status int
	asked  []string
	sent   []http.Header
}

func device(token string) map[string]any {
	return map[string]any{"type": "device", "device": "A device of the owner's", "token": token, "tokenDisabled": false, "owned": true, "createdAt": "2026-01-01T00:00:00Z"}
}

func server(token string, account int64) map[string]any {
	return map[string]any{
		"type": "server", "token": token, "owned": false, "createdAt": "2026-01-01T00:00:00Z",
		"invited": map[string]any{"id": account, "uuid": "0123456789abcdef", "title": "Someone", "username": "", "thumb": "", "scrobbleTypes": ""},
		"settings": map[string]any{
			"allowCameraUpload": false, "allowChannels": false, "allowSubtitleAdmin": false, "allowSync": false, "allowTuners": 0,
			"filterAll": nil, "filterMovies": "", "filterMusic": "", "filterPhotos": "", "filterTelevision": "",
		},
		"sections": []any{map[string]any{"key": 1, "createdAt": "2026-01-01T00:00:00Z"}},
	}
}

// filtered is a server token's entry with its share's filters set.
func filtered(m map[string]any, all any, movies, shows string) map[string]any {
	set := m["settings"].(map[string]any)
	set["filterAll"], set["filterMovies"], set["filterTelevision"] = all, movies, shows
	return m
}

func member(id int64, restricted bool, profile any) map[string]any {
	return map[string]any{
		"id": id, "uuid": "0123456789abcdef", "title": "Someone", "username": nil, "email": nil, "friendlyName": "", "thumb": "",
		"hasPassword": false, "restricted": restricted, "updatedAt": 1, "restrictionProfile": profile, "admin": false, "guest": false, "protected": false,
	}
}

func (p *plexTV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, r.Method+" "+r.URL.Path)
	p.sent = append(p.sent, r.Header.Clone())
	if p.status != 0 {
		w.WriteHeader(p.status)
		return
	}
	if r.Header.Get("X-Plex-Token") != serverToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.URL.Path {
	case "/api/v2/server/access_tokens":
		_ = json.NewEncoder(w).Encode(p.tokens)
	case "/api/v2/home/users":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "A Home", "guestEnabled": false, "subscription": true, "users": p.users})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *plexTV) set(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

func (p *plexTV) times() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

func newDirectory(t *testing.T) (*plexaccounts.Directory, *plexTV) {
	t.Helper()
	p := &plexTV{
		tokens: []map[string]any{
			device("an-owners-device"), device(serverToken),
			filtered(server("a-managed-members", 11), nil, "label!=A+label+left+out", "label!=A+label+left+out"),
			filtered(server("a-kids", 12), nil, youngerKid, youngerKid),
			filtered(server("a-friends", 13), "contentRating!=NC-17", "contentRating!=R%2CX|label=Family+night", ""),
			server("a-full-home-members", 14),
			func() map[string]any { m := server("a-disabled-one", 11); m["tokenDisabled"] = true; return m }(),
			{"type": "server", "token": "one-with-no-account", "owned": false},
		},
		users: []map[string]any{
			func() map[string]any { m := member(1, false, nil); m["admin"] = true; return m }(),
			member(11, true, nil), member(12, true, "little_kid"), member(14, false, nil),
		},
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &plexaccounts.Directory{URL: srv.URL + "/", Token: func() string { return serverToken }, Logger: slog.New(slog.DiscardHandler)}, p
}

// A token is the account plex.tv made it for: the owner's devices are the
// owner; a member of the owner's Home that plex.tv calls restricted is a
// managed account, with the restriction profile it is under; a friend, and
// a Home member with a sign-in of their own, are neither. A disabled token
// and one with no account are nobody's. Each carries what its share's
// filters let it be shown: a restriction profile is the ratings plex.tv
// wrote for it, and a label left out limits nothing outside the library.
func TestATokenIsTheAccountPlexTVMadeItFor(t *testing.T) {
	d, p := newDirectory(t)
	_, known := d.Lookup("a-managed-members")
	require.False(t, known, "nothing is known before the lists are read")

	n, err := d.Refresh(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 6, n)
	for token, want := range map[string]plexaccounts.Account{
		"an-owners-device":  {Owner: true},
		serverToken:         {Owner: true},
		"a-managed-members": {ID: 11, Managed: true},
		"a-kids": {
			ID: 12, Managed: true, Profile: "little_kid",
			Movies: plexaccounts.Limits{{AllowRatings: youngerKidRatings}}, Shows: plexaccounts.Limits{{AllowRatings: youngerKidRatings}},
		},
		"a-friends": {
			ID:     13,
			Movies: plexaccounts.Limits{{ExcludeRatings: []string{"NC-17"}}, {ExcludeRatings: []string{"R", "X"}, NeedsLabel: true}},
			Shows:  plexaccounts.Limits{{ExcludeRatings: []string{"NC-17"}}},
		},
		"a-full-home-members": {ID: 14},
	} {
		got, known := d.Lookup(token)
		require.True(t, known, token)
		assert.Equal(t, want, got, token)
	}
	for _, token := range []string{"a-disabled-one", "one-with-no-account", "one-never-listed", ""} {
		_, known := d.Lookup(token)
		assert.False(t, known, token)
	}

	// The lists are asked as the server's owner, in JSON, and nothing else.
	require.Equal(t, []string{"GET /api/v2/server/access_tokens", "GET /api/v2/home/users"}, p.asked)
	for _, h := range p.sent {
		assert.Equal(t, serverToken, h.Get("X-Plex-Token"))
		assert.Equal(t, "application/json", h.Get("Accept"))
	}
}

// A read that fails keeps what was read before; with no server token
// nothing is asked.
func TestAFailedReadKeepsTheLastLists(t *testing.T) {
	d, p := newDirectory(t)
	_, err := d.Refresh(context.Background())
	require.NoError(t, err)

	for _, status := range []int{http.StatusServiceUnavailable, http.StatusUnauthorized, http.StatusConflict} {
		p.set(func() { p.status = status })
		_, err = d.Refresh(context.Background())
		require.Error(t, err)
		assert.NotContains(t, err.Error(), serverToken)
		a, known := d.Lookup("a-managed-members")
		require.True(t, known)
		assert.True(t, a.Managed)
	}

	before := p.times()
	none := &plexaccounts.Directory{URL: d.URL, Token: func() string { return "" }, Logger: slog.New(slog.DiscardHandler)}
	_, err = none.Refresh(context.Background())
	require.Error(t, err)
	assert.Equal(t, before, p.times(), "an unclaimed server asks plex.tv nothing")
}

// Run reads the lists at once, and again when a token they do not name is
// asked about: a member added since is known a moment after their first
// request. It is asked again for a miss once a minute at most.
func TestATokenNotListedHasTheListsReadAgain(t *testing.T) {
	d, p := newDirectory(t)
	d.Every = time.Hour
	now := time.Now()
	var mu sync.Mutex
	d.SetClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	require.Eventually(t, func() bool { _, known := d.Lookup("a-managed-members"); return known }, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, 2, p.times(), "a miss before the first read has nothing read twice")

	// A token the lists do not name has them read again.
	_, known := d.Lookup("a-new-members")
	require.False(t, known, "Lookup never waits for plex.tv")
	require.Eventually(t, func() bool { return p.times() == 4 }, 5*time.Second, 5*time.Millisecond)

	// The member is added at plex.tv; a miss within the minute reads
	// nothing, and one a minute on finds them.
	p.set(func() {
		p.tokens = append(p.tokens, server("a-new-members", 15))
		p.users = append(p.users, member(15, true, nil))
	})
	_, known = d.Lookup("a-new-members")
	require.False(t, known)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 4, p.times())

	mu.Lock()
	now = now.Add(plexaccounts.MissEvery + time.Second)
	mu.Unlock()
	_, known = d.Lookup("a-new-members")
	require.False(t, known)
	require.Eventually(t, func() bool { a, known := d.Lookup("a-new-members"); return known && a.Managed }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 6, p.times())

	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

// A Directory does not run without a logger.
func TestRunRefusesNoLogger(t *testing.T) {
	require.Error(t, (&plexaccounts.Directory{}).Run(context.Background()))
}
