// Package accounts tells which plex.tv account sent the server a request,
// by the token the request carries.
//
// A client never sends the server its account's own token. The owner's
// devices each send a token of their own, and every other account sends the
// one plex.tv made for that account and this server. plex.tv lists them all
// to the server's owner (GET /api/v2/server/access_tokens, which PMS itself
// reads to check a token it has not seen), each one that is not the owner's
// with the account it was made for; and the members of the owner's Plex
// Home (GET /api/v2/home/users) say which of those accounts are managed
// ones and which are under a restriction profile. The token list also holds
// each share's filters, which is where plex.tv writes what an account may be
// shown: the ratings a restriction profile allows too. On the owner's server,
// 2026-12-30: 18 device tokens of the owner's, and a server token each for
// four managed Home members and one friend; the token a managed member's
// app sent the server was the one listed for that member.
//
// A token is kept as its SHA-256 alone.
package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultURL is plex.tv's API.
	DefaultURL = "https://plex.tv"
	// DefaultEvery is how often the lists are read again: an account
	// joins a Home, or is put under a restriction profile, a few times a
	// year.
	DefaultEvery = 15 * time.Minute
	// missEvery is how often a token the lists do not name has them read
	// again ahead of time: a new member's first request.
	missEvery = time.Minute
	// retryEvery is how soon a read that failed is tried again.
	retryEvery = time.Minute

	tokensPath = "/api/v2/server/access_tokens"
	homePath   = "/api/v2/home/users"
	timeout    = 30 * time.Second
	// maxBody caps one list: a token is some 400 bytes of it.
	maxBody = 8 << 20
)

var (
	errNoLogger = errors.New("accounts: Logger is required")
	errNoToken  = errors.New("the server holds no plex.tv token")
)

// Account is whose a token is.
type Account struct {
	// ID is the plex.tv account; 0 for the owner, whose tokens plex.tv
	// lists with no account.
	ID int64
	// Owner is the server's owner: one of the owner's own devices.
	Owner bool
	// Managed is a managed account of the owner's Plex Home, which has no
	// sign-in of its own (plex.tv calls it restricted).
	Managed bool
	// Profile is the restriction profile the Home's admin put the account
	// under (little_kid, older_kid, teen); empty for none.
	Profile string
	// Movies and Shows are what the account's share lets it be shown of
	// each kind: plex.tv's filterAll with filterMovies, and with
	// filterTelevision. The owner has none.
	Movies, Shows Limits
}

// Directory keeps the accounts by token. Run reads the lists; Lookup never
// waits for plex.tv.
type Directory struct {
	// URL is where the two lists are read: plex.tv's API, or a relay of it
	// (the manager's, which has the plex.tv lease holder ask). DefaultURL
	// when empty.
	URL string
	// Token is the server's own plex.tv token, read at each read of the
	// lists; with none nothing is read.
	Token func() string
	// Client asks; nil is a client of this package's own.
	Client *http.Client
	// Every is how often the lists are read again; DefaultEvery when zero.
	Every time.Duration
	// Logger is required. No line of it holds a token or a name.
	Logger *slog.Logger

	once     sync.Once
	nudge    chan struct{}
	mu       sync.RWMutex
	byToken  map[[sha256.Size]byte]Account
	lastMiss time.Time
	now      func() time.Time
}

func (d *Directory) init() {
	d.once.Do(func() {
		d.nudge = make(chan struct{}, 1)
		if d.now == nil {
			d.now = time.Now
		}
	})
}

// Lookup is the account token was made for; false when the lists do not
// name it, or have not been read. A token they do not name has them read
// again soon, so a new member is known a moment after their first request.
func (d *Directory) Lookup(token string) (Account, bool) {
	if token == "" {
		return Account{}, false
	}
	d.init()
	d.mu.RLock()
	a, ok := d.byToken[sha256.Sum256([]byte(token))]
	d.mu.RUnlock()
	if ok {
		return a, true
	}
	d.mu.Lock()
	// Before the first read there is nothing to read again: Run is at it.
	again := d.byToken != nil && d.now().Sub(d.lastMiss) >= missEvery
	if again {
		d.lastMiss = d.now()
	}
	d.mu.Unlock()
	if again {
		select {
		case d.nudge <- struct{}{}:
		default:
		}
	}
	return Account{}, false
}

// Run reads the lists now, then every Every and when a token they do not
// name was asked about, until ctx ends. A read that fails keeps the lists
// last read, is said once, and is tried again in a minute.
func (d *Directory) Run(ctx context.Context) error {
	if d.Logger == nil {
		return errNoLogger
	}
	d.init()
	every := d.Every
	if every <= 0 {
		every = DefaultEvery
	}
	failing := false
	for {
		wait := every
		switch n, err := d.Refresh(ctx); {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			if !failing {
				d.Logger.WarnContext(ctx, "the accounts with access to the server could not be read; the last read stays", "err", err)
				failing = true
			}
			wait = retryEvery
		default:
			if failing {
				d.Logger.InfoContext(ctx, "the accounts with access to the server are read again", "tokens", n)
				failing = false
			} else {
				d.Logger.DebugContext(ctx, "read the accounts with access to the server", "tokens", n)
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		case <-d.nudge:
			timer.Stop()
		}
	}
}

// listed is one entry of plex.tv's token list, as far as it is read.
type listed struct {
	Token    string `json:"token"`
	Owned    bool   `json:"owned"`
	Disabled bool   `json:"tokenDisabled"`
	Invited  *struct {
		ID int64 `json:"id"`
	} `json:"invited"`
	Settings *struct {
		All    string `json:"filterAll"`
		Movies string `json:"filterMovies"`
		Shows  string `json:"filterTelevision"`
	} `json:"settings"`
}

// home is the owner's Plex Home, as far as it is read.
type home struct {
	Users []struct {
		ID         int64  `json:"id"`
		Restricted bool   `json:"restricted"`
		Profile    string `json:"restrictionProfile"`
	} `json:"users"`
}

// Refresh reads the two lists once and keeps what they say: how many
// tokens that is. An error keeps what was read before.
func (d *Directory) Refresh(ctx context.Context) (int, error) {
	d.init()
	token := ""
	if d.Token != nil {
		token = d.Token()
	}
	if token == "" {
		return 0, errNoToken
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var tokens []listed
	if err := d.get(ctx, token, tokensPath, &tokens); err != nil {
		return 0, fmt.Errorf("the tokens with access: %w", err)
	}
	var members home
	if err := d.get(ctx, token, homePath, &members); err != nil {
		return 0, fmt.Errorf("the Home's members: %w", err)
	}
	type member struct {
		managed bool
		profile string
	}
	byID := make(map[int64]member, len(members.Users))
	for _, u := range members.Users {
		byID[u.ID] = member{managed: u.Restricted, profile: u.Profile}
	}
	byToken := make(map[[sha256.Size]byte]Account, len(tokens))
	for _, t := range tokens {
		if t.Token == "" || t.Disabled {
			continue
		}
		a := Account{Owner: t.Owned}
		if !t.Owned {
			if t.Invited == nil || t.Invited.ID == 0 {
				continue
			}
			m := byID[t.Invited.ID]
			a.ID, a.Managed, a.Profile = t.Invited.ID, m.managed, m.profile
			if set := t.Settings; set != nil {
				a.Movies, a.Shows = ParseLimits(set.All, set.Movies), ParseLimits(set.All, set.Shows)
			}
		}
		byToken[sha256.Sum256([]byte(t.Token))] = a
	}
	d.mu.Lock()
	d.byToken = byToken
	d.mu.Unlock()
	return len(byToken), nil
}

// get reads one list into v. Its error names the path and never the
// answer, which holds every account's token.
func (d *Directory) get(ctx context.Context, token, path string, v any) error {
	base := d.URL
	if base == "" {
		base = DefaultURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", token)
	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var asked *url.Error
		if errors.As(err, &asked) {
			err = asked.Err
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case err != nil:
		return err
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("status %d", resp.StatusCode)
	case len(body) > maxBody:
		return fmt.Errorf("longer than %d bytes", maxBody)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return errors.New("not the JSON expected")
	}
	return nil
}
