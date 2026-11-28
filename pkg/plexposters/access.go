package plexposters

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// allowedFor is how long Plex's yes for a token and a library is kept.
	allowedFor = 10 * time.Minute
	// refusedFor is how long its no is kept: long enough that a grid of a
	// refused client does not ask Plex once per poster.
	refusedFor = time.Minute
	// maxAccess is how many answers are kept; one more empties them.
	maxAccess = 4096
	// accessTimeout bounds one question to Plex.
	accessTimeout = 5 * time.Second
	// maxAccessBody caps what is read of Plex's answer before it is let go.
	maxAccessBody = 64 << 10
)

// Access asks Plex whether a client may see an item, and remembers the
// answer per token and library: a shared user sees the libraries shared
// with them, and a compact poster is an item's poster like any other. The
// token is the client's own; it is kept only as its SHA-256.
type Access struct {
	// Target is Plex, host:port.
	Target string
	// HTTP asks Plex. Nil is a client that trusts the pod's own Plex.
	HTTP *http.Client
	// Now is the clock. Nil is the wall clock.
	Now func() time.Time

	once   sync.Once
	client *http.Client

	mu      sync.Mutex
	answers map[accessKey]accessAnswer
}

type accessKey struct {
	token   [sha256.Size]byte
	section int64
}

type accessAnswer struct {
	allowed bool
	until   time.Time
}

func (a *Access) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// tokenOf is the token a request carries, in its header or its query.
func tokenOf(req *http.Request) string {
	if t := req.Header.Get("X-Plex-Token"); t != "" {
		return t
	}
	return req.URL.Query().Get("X-Plex-Token")
}

// Allowed reports whether Plex would show item, a row of library section,
// to the client that sent from. No token, a refusal and a failure to ask
// are all no.
func (a *Access) Allowed(ctx context.Context, from *http.Request, section, item int64) bool {
	token := tokenOf(from)
	if token == "" {
		return false
	}
	key := accessKey{token: sha256.Sum256([]byte(token)), section: section}
	now := a.now()
	a.mu.Lock()
	answer, known := a.answers[key]
	a.mu.Unlock()
	if known && now.Before(answer.until) {
		return answer.allowed
	}
	allowed, asked := a.ask(ctx, from, token, item)
	if !asked {
		return false
	}
	answer = accessAnswer{allowed: allowed, until: now.Add(refusedFor)}
	if allowed {
		answer.until = now.Add(allowedFor)
	}
	a.mu.Lock()
	if a.answers == nil || len(a.answers) >= maxAccess {
		a.answers = map[accessKey]accessAnswer{}
	}
	a.answers[key] = answer
	a.mu.Unlock()
	return allowed
}

// ask puts the question to Plex: the item itself, with the client's token.
// asked is false when Plex gave no answer.
func (a *Access) ask(ctx context.Context, from *http.Request, token string, item int64) (allowed, asked bool) {
	a.once.Do(func() {
		a.client = a.HTTP
		if a.client == nil {
			// Plex is in this pod, across the link the proxy owns
			// (pkg/plexhubs does the same).
			a.client = &http.Client{Transport: &http.Transport{
				TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the pod's own Plex
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     30 * time.Second,
			}}
		}
	})
	ctx, cancel := context.WithTimeout(ctx, accessTimeout)
	defer cancel()
	// What the client's connection was, the request to Plex is: Plex can
	// be set to refuse plain HTTP.
	scheme := "http://"
	if from.TLS != nil {
		scheme = "https://"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+a.Target+"/library/metadata/"+strconv.FormatInt(item, 10), nil)
	if err != nil {
		return false, false
	}
	req.Host = from.Host
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/json")
	// The answer's status is all that is read: no item is asked for.
	req.Header.Set("X-Plex-Container-Start", "0")
	req.Header.Set("X-Plex-Container-Size", "0")
	resp, err := a.client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAccessBody))
	return resp.StatusCode == http.StatusOK, true
}
