// Package api administers a Plex Media Server over its HTTP API: the
// metadata providers, their agents and the library sections that use them,
// and the refreshes that bring a library up to date. Every call is admin
// only; the token is the server's own (cmd/manager's plexToken).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxBody caps every response. Plex's own lists are far smaller.
const maxBody = 1 << 20

// defaultHTTP is used when a Client has none. The timeout bounds a Plex that
// accepts a connection and never answers, which would otherwise hold the
// caller -- the clustarr watch's event handlers among them -- for ever.
var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

var (
	ErrConflict         = errors.New("plex: conflict")
	ErrNotFound         = errors.New("plex: not found")
	ErrBadRequest       = errors.New("plex: bad request")
	ErrResponseTooLarge = errors.New("plex: response too large")
)

// Client administers one Plex Media Server.
type Client struct {
	// BaseURL is Plex's address, "http://host:port".
	BaseURL string
	// Token returns the X-Plex-Token. It is read per call because Plex
	// rewrites it.
	Token func() string
	// HTTP is nil for a client with a 30 s timeout.
	HTTP *http.Client
}

// Provider is a registered metadata provider.
type Provider struct {
	ID         int    `json:"id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	URI        string `json:"uri"`
}

// Group is a metadata agent: a primary provider plus any others combined
// with it.
type Group struct {
	ID                int    `json:"id"`
	Title             string `json:"title"`
	PrimaryIdentifier string `json:"primaryIdentifier"`
}

// Location is one folder of a library section.
type Location struct {
	Path string `json:"path"`
}

// Section is a library section. Agent is its group's primary identifier.
type Section struct {
	Key      string     `json:"key"`
	Type     string     `json:"type"`
	Title    string     `json:"title"`
	Agent    string     `json:"agent"`
	Scanner  string     `json:"scanner"`
	Language string     `json:"language"`
	Location []Location `json:"Location"`
}

// NewSection is a library to create. Type is "movie", "show" or "artist".
type NewSection struct {
	Name, Type, Agent, Scanner, Language string
	GroupID                              int
	Locations                            []string
}

// sectionTypes are the numeric types /library/sections/all takes.
var sectionTypes = map[string]int{"movie": 1, "show": 2, "artist": 8}

// Providers lists the registered metadata providers.
func (c *Client) Providers(ctx context.Context) ([]Provider, error) {
	var out struct {
		MediaContainer struct {
			MetadataAgentProvider []Provider `json:"MetadataAgentProvider"`
		} `json:"MediaContainer"`
	}
	err := c.do(ctx, http.MethodGet, "/media/providers/metadata", nil, &out)
	return out.MediaContainer.MetadataAgentProvider, err
}

// AddProvider registers the provider whose root is uri. PMS fetches the
// root itself and refuses one that is not a valid MediaProvider.
func (c *Client) AddProvider(ctx context.Context, uri string) error {
	return c.do(ctx, http.MethodPost, "/media/providers/metadata", url.Values{"uri": {uri}}, nil)
}

// UpdateProvider points a registered provider at a new root.
func (c *Client) UpdateProvider(ctx context.Context, id int, uri string) error {
	return c.do(ctx, http.MethodPut, "/media/providers/metadata/"+strconv.Itoa(id), url.Values{"uri": {uri}}, nil)
}

// Groups lists the metadata agents.
func (c *Client) Groups(ctx context.Context) ([]Group, error) {
	var out struct {
		MediaContainer struct {
			MetadataAgentProviderGroup []Group `json:"MetadataAgentProviderGroup"`
		} `json:"MediaContainer"`
	}
	err := c.do(ctx, http.MethodGet, "/media/providers/metadata/group", nil, &out)
	return out.MediaContainer.MetadataAgentProviderGroup, err
}

// AddGroup creates an agent whose primary provider is primaryIdentifier.
// PMS adds that provider as the group's first item itself.
func (c *Client) AddGroup(ctx context.Context, title, primaryIdentifier string) error {
	return c.do(ctx, http.MethodPost, "/media/providers/metadata/group",
		url.Values{"title": {title}, "primaryIdentifier": {primaryIdentifier}}, nil)
}

// Sections lists the library sections.
func (c *Client) Sections(ctx context.Context) ([]Section, error) {
	var out struct {
		MediaContainer struct {
			Directory []Section `json:"Directory"`
		} `json:"MediaContainer"`
	}
	err := c.do(ctx, http.MethodGet, "/library/sections/all", nil, &out)
	return out.MediaContainer.Directory, err
}

// CreateSection creates a library in the form PMS's API documents. If PMS
// does not serve that form or refuses it, it retries in the older form
// working third-party code uses (spec §5.3).
func (c *Client) CreateSection(ctx context.Context, s NewSection) error {
	q := url.Values{
		"name": {s.Name}, "type": {strconv.Itoa(sectionTypes[s.Type])}, "agent": {s.Agent},
		"scanner": {s.Scanner}, "language": {s.Language},
		"metadataAgentProviderGroupId": {strconv.Itoa(s.GroupID)},
	}
	for _, l := range s.Locations {
		q.Add("locations", l)
	}
	err := c.do(ctx, http.MethodPost, "/library/sections/all", q, nil)
	// PMS 1.43.4 does not serve the documented form (404); a PMS that
	// serves it but rejects the request answers 400.
	if !errors.Is(err, ErrBadRequest) && !errors.Is(err, ErrNotFound) {
		return err
	}
	legacy := url.Values{
		"name": {s.Name}, "type": {s.Type}, "agent": {s.Agent}, "scanner": {s.Scanner},
		"language": {s.Language}, "metadataAgentProviderGroupId": {strconv.Itoa(s.GroupID)},
	}
	for _, l := range s.Locations {
		legacy.Add("location", l)
	}
	return c.do(ctx, http.MethodPost, "/library/sections", legacy, nil)
}

// SetSectionAgent moves a library onto an agent. PMS refuses the edit
// without agent, so it is always sent.
func (c *Client) SetSectionAgent(ctx context.Context, key, agent string, groupID int) error {
	return c.do(ctx, http.MethodPut, "/library/sections/"+url.PathEscape(key),
		url.Values{"agent": {agent}, "metadataAgentProviderGroupId": {strconv.Itoa(groupID)}}, nil)
}

// RenameSection gives the library s the title name, in place. Plex Web's
// edit sends the section's agent, scanner, language and every location
// again beside the name, and so does this: PMS refuses an edit without
// agent, and an edit that names no location is not known to keep them.
// groupID, when not 0, is the agent's group, sent as SetSectionAgent
// sends it. Not recorded against a server.
func (c *Client) RenameSection(ctx context.Context, s Section, name string, groupID int) error {
	q := url.Values{"name": {name}, "agent": {s.Agent}}
	if s.Scanner != "" {
		q.Set("scanner", s.Scanner)
	}
	if s.Language != "" {
		q.Set("language", s.Language)
	}
	if groupID != 0 {
		q.Set("metadataAgentProviderGroupId", strconv.Itoa(groupID))
	}
	for _, l := range s.Location {
		q.Add("location", l.Path)
	}
	return c.do(ctx, http.MethodPut, "/library/sections/"+url.PathEscape(s.Key), q, nil)
}

// SectionPrefs reads a library section's advanced settings, by id. PMS
// answers every value as a string, booleans as "true" or "false".
func (c *Client) SectionPrefs(ctx context.Context, key string) (map[string]string, error) {
	var out struct {
		MediaContainer struct {
			Setting []struct {
				ID    string `json:"id"`
				Value string `json:"value"`
			} `json:"Setting"`
		} `json:"MediaContainer"`
	}
	if err := c.do(ctx, http.MethodGet, "/library/sections/"+url.PathEscape(key)+"/prefs", nil, &out); err != nil {
		return nil, err
	}
	prefs := make(map[string]string, len(out.MediaContainer.Setting))
	for _, s := range out.MediaContainer.Setting {
		prefs[s.ID] = s.Value
	}
	return prefs, nil
}

// SetSectionPrefs writes advanced settings of a library section, leaving
// the others as they are.
func (c *Client) SetSectionPrefs(ctx context.Context, key string, prefs map[string]string) error {
	q := url.Values{}
	for name, value := range prefs {
		q.Set(name, value)
	}
	return c.do(ctx, http.MethodPut, "/library/sections/"+url.PathEscape(key)+"/prefs", q, nil)
}

// ServerPref is one of the server's settings: its value, and Plex's
// default for it.
type ServerPref struct {
	Value   string
	Default string
}

// ServerPrefs reads the server's settings (/:/prefs), by id. PMS answers
// every value as a string, booleans as "true" or "false" or "1" and "0".
func (c *Client) ServerPrefs(ctx context.Context) (map[string]ServerPref, error) {
	var out struct {
		MediaContainer struct {
			Setting []struct {
				ID      string `json:"id"`
				Value   any    `json:"value"`
				Default any    `json:"default"`
			} `json:"Setting"`
		} `json:"MediaContainer"`
	}
	if err := c.do(ctx, http.MethodGet, "/:/prefs", nil, &out); err != nil {
		return nil, err
	}
	prefs := make(map[string]ServerPref, len(out.MediaContainer.Setting))
	for _, s := range out.MediaContainer.Setting {
		prefs[s.ID] = ServerPref{Value: prefString(s.Value), Default: prefString(s.Default)}
	}
	return prefs, nil
}

// prefString is a setting's value as Plex takes it back: PMS answers a
// boolean as JSON true or false and a number as a number.
func prefString(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case bool:
		if v {
			return "1"
		}
		return "0"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		return v
	}
	return fmt.Sprint(v)
}

// SetServerPrefs writes server settings, leaving the others as they are.
// Plex takes them at once; no restart.
func (c *Client) SetServerPrefs(ctx context.Context, prefs map[string]string) error {
	q := url.Values{}
	for name, value := range prefs {
		q.Set(name, value)
	}
	return c.do(ctx, http.MethodPut, "/:/prefs", q, nil)
}

// PlayerProduct is the product of the player whose playback is transcode
// session id (e.g. "Plex Web"), from /status/sessions; "" when no playback
// names that session.
func (c *Client) PlayerProduct(ctx context.Context, id string) (string, error) {
	var out struct {
		MediaContainer struct {
			Metadata []struct {
				Player struct {
					Product string `json:"product"`
				} `json:"Player"`
				TranscodeSession struct {
					Key string `json:"key"`
				} `json:"TranscodeSession"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := c.do(ctx, http.MethodGet, "/status/sessions", nil, &out); err != nil {
		return "", err
	}
	for _, m := range out.MediaContainer.Metadata {
		if k := m.TranscodeSession.Key; k == id || k == "/transcode/sessions/"+id {
			return m.Player.Product, nil
		}
	}
	return "", nil
}

// RefreshSection scans a library. An empty path scans the whole library,
// and force re-reads metadata for items already there.
func (c *Client) RefreshSection(ctx context.Context, key, path string, force bool) error {
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	if force {
		q.Set("force", "1")
	}
	return c.do(ctx, http.MethodPost, "/library/sections/"+url.PathEscape(key)+"/refresh", q, nil)
}

// RefreshItem re-reads one item's metadata from its agent.
func (c *Client) RefreshItem(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodPut, "/library/metadata/"+strconv.FormatInt(id, 10)+"/refresh", nil, nil)
}

// Get reads path and decodes Plex's JSON answer into out: what
// pkg/plex/activity reads, through the same token, cap and errors as the
// rest.
func (c *Client) Get(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, q, out)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, out any) error {
	return c.doLimit(ctx, method, path, q, out, maxBody)
}

// doLimit is do with its own body cap: a Live TV channel map carries a row
// per channel, past the 1 MiB every other answer fits.
func (c *Client) doLimit(ctx context.Context, method, path string, q url.Values, out any, limit int) error {
	body, err := c.send(ctx, method, path, q, nil, limit)
	if err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s %s: decode: %w", method, path, err)
	}
	return nil
}

// send makes one request and returns the body of a 2xx answer. h is sent
// over the defaults (Accept: application/json, the token): what a Plex
// client says about itself, for the calls PMS answers per client.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, h http.Header, limit int) ([]byte, error) {
	return c.sendBody(ctx, method, path, q, h, nil, limit)
}

// sendBody is send with a request body, such as an uploaded image.
func (c *Client) sendBody(ctx context.Context, method, path string, q url.Values, h http.Header, body io.Reader, limit int) ([]byte, error) {
	req, hc, err := c.request(ctx, method, path, q, h, body)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read: %w", method, path, err)
	}
	if len(answer) > limit {
		return nil, fmt.Errorf("%s %s: %w", method, path, ErrResponseTooLarge)
	}
	if err := statusError(method, path, resp, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// open is send for a body read as a stream, such as a media segment: the
// caller reads and closes a 2xx answer's body.
func (c *Client) open(ctx context.Context, method, path string, q url.Values, h http.Header) (*http.Response, error) {
	req, hc, err := c.request(ctx, method, path, q, h, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return nil, statusError(method, path, resp, body)
}

func (c *Client) request(ctx context.Context, method, path string, q url.Values, h http.Header, body io.Reader) (*http.Request, *http.Client, error) {
	u := strings.TrimRight(c.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.Token != nil {
		if t := c.Token(); t != "" {
			req.Header.Set("X-Plex-Token", t)
		}
	}
	maps.Copy(req.Header, h)
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	return req, hc, nil
}

// statusError is a non-2xx answer as an error, its sentinel where it has one.
func statusError(method, path string, resp *http.Response, body []byte) error {
	switch {
	case resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("%s %s: %w", method, path, ErrConflict)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s %s: %w", method, path, ErrNotFound)
	case resp.StatusCode == http.StatusBadRequest:
		return fmt.Errorf("%s %s: %w: %s", method, path, ErrBadRequest, snippet(body))
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, snippet(body))
	}
	return nil
}

// snippet keeps an error readable when Plex answers with a page.
func snippet(b []byte) string {
	const n = 256
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
