package users

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultPlexTV is plex.tv's address.
const DefaultPlexTV = "https://plex.tv"

// maxBody caps every plex.tv answer: a friend list carries a row per user.
const maxBody = 8 << 20

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

// Sentinels of plex.tv's answers.
var (
	ErrUnauthorized = errors.New("plex.tv: unauthorized")
	ErrNotFound     = errors.New("plex.tv: not found")
	ErrRateLimited  = errors.New("plex.tv: rate limited")
)

// StatusError is a non-2xx answer. It unwraps to the sentinel of a 401, 404
// or 429.
type StatusError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("plex.tv %s %s: %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (e *StatusError) Unwrap() error {
	switch e.Status {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusTooManyRequests:
		return ErrRateLimited
	}
	return nil
}

// Refused reports an answer that says the request itself is wrong (a 4xx
// other than 401, 404, 408 and 429), which asking again will not change.
func Refused(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Status {
	case http.StatusUnauthorized, http.StatusNotFound, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	}
	return se.Status >= 400 && se.Status < 500
}

// Client is the owner account's plex.tv API.
type Client struct {
	// BaseURL is plex.tv's address; empty is DefaultPlexTV.
	BaseURL string
	// Token is the account's X-Plex-Token, read per call.
	Token func() string
	// ClientID is the X-Plex-Client-Identifier.
	ClientID string
	// HTTP is nil for a client with a 30 s timeout.
	HTTP *http.Client
}

// User is a plex.tv user of the owner's: a friend or a Home member.
type User struct {
	ID                                          int64
	Title, Username, Email, Thumb               string
	Home                                        bool
	AllowSync, AllowCameraUpload, AllowChannels bool
	FilterMovies, FilterTelevision, FilterMusic string
	Servers                                     []UserServer
}

// UserServer is a server shared with a user.
type UserServer struct {
	// ID is the share's id (serverShareId in the shared_servers calls).
	ID                int64
	Name              string
	MachineIdentifier string
	// LastSeenAt is epoch seconds, 0 for never.
	LastSeenAt   int64
	NumLibraries int
	AllLibraries bool
	Pending      bool
}

// Invite is a pending invite the owner sent.
type Invite struct {
	ID                            int64
	Email, Username, Title, Thumb string
	Friend, Home, Server          bool
	CreatedAt                     int64
	Servers                       []InviteServer
}

// InviteServer is a server an invite names.
type InviteServer struct{ Name, MachineIdentifier string }

// Section is one of a server's library sections as plex.tv knows it.
type Section struct {
	ID    int64
	Key   string
	Title string
	// Type is movie, show, artist or photo.
	Type string
	// Shared is set in a share's own list: the section is shared.
	Shared bool
}

// Settings are the share's features and filters, which plex.tv keeps per
// user.
type Settings struct {
	AllowSync, AllowCameraUpload, AllowChannels bool
	Movies, Television, Music                   Filter
}

// InviteRequest is an invite to send: the sections to share, the account
// as an email or username (UserID zero) or as a known friend (UserID).
type InviteRequest struct {
	SectionIDs []int64
	Email      string
	UserID     int64
	Settings   Settings
}

// node is any XML element: plex.tv wraps the same rows in different
// containers, so the decoder finds them by name wherever they sit.
type node struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []node     `xml:",any"`
}

func (n node) attr(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (n node) int(name string) int64 {
	v, _ := strconv.ParseInt(n.attr(name), 10, 64)
	return v
}

func (n node) flag(name string) bool {
	switch strings.ToLower(n.attr(name)) {
	case "1", "true":
		return true
	}
	return false
}

// find is every descendant element called name, not looking inside one.
func (n node) find(name string) []node {
	var out []node
	for _, c := range n.Children {
		if c.XMLName.Local == name {
			out = append(out, c)
			continue
		}
		out = append(out, c.find(name)...)
	}
	return out
}

func parseXML(b []byte) (node, error) {
	var n node
	if len(bytes.TrimSpace(b)) == 0 {
		return n, nil
	}
	if err := xml.Unmarshal(b, &n); err != nil {
		return n, fmt.Errorf("plex.tv: decode: %w", err)
	}
	return n, nil
}

func sectionOf(n node) Section {
	t := n.attr("type")
	if t == "tvshow" {
		t = "show"
	}
	return Section{ID: n.int("id"), Key: n.attr("key"), Title: n.attr("title"), Type: t, Shared: n.flag("shared")}
}

// ListUsers is GET /api/users.
func (c *Client) ListUsers(ctx context.Context) ([]User, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/users", nil, nil, "application/xml")
	if err != nil {
		return nil, err
	}
	root, err := parseXML(body)
	if err != nil {
		return nil, err
	}
	var out []User
	for _, e := range root.find("User") {
		u := User{
			ID: e.int("id"), Title: e.attr("title"), Username: e.attr("username"), Email: e.attr("email"),
			Thumb: e.attr("thumb"), Home: e.flag("home"),
			AllowSync: e.flag("allowSync"), AllowCameraUpload: e.flag("allowCameraUpload"), AllowChannels: e.flag("allowChannels"),
			FilterMovies: e.attr("filterMovies"), FilterTelevision: e.attr("filterTelevision"), FilterMusic: e.attr("filterMusic"),
		}
		for _, s := range e.find("Server") {
			u.Servers = append(u.Servers, UserServer{
				ID: s.int("id"), Name: s.attr("name"), MachineIdentifier: s.attr("machineIdentifier"),
				LastSeenAt: s.int("lastSeenAt"), NumLibraries: int(s.int("numLibraries")),
				AllLibraries: s.flag("allLibraries"), Pending: s.flag("pending"),
			})
		}
		out = append(out, u)
	}
	return out, nil
}

// ListPendingInvites is GET /api/invites/requested: the invites the owner
// sent, to every server of theirs.
func (c *Client) ListPendingInvites(ctx context.Context) ([]Invite, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/invites/requested", nil, nil, "application/xml")
	if err != nil {
		return nil, err
	}
	root, err := parseXML(body)
	if err != nil {
		return nil, err
	}
	var out []Invite
	for _, e := range root.find("Invite") {
		inv := Invite{
			ID: e.int("id"), Email: e.attr("email"), Username: e.attr("username"), Title: e.attr("friendlyName"),
			Thumb: e.attr("thumb"), Friend: e.flag("friend"), Home: e.flag("home"), Server: e.flag("server"),
			CreatedAt: e.int("createdAt"),
		}
		if inv.Title == "" {
			inv.Title = e.attr("title")
		}
		for _, s := range e.find("Server") {
			inv.Servers = append(inv.Servers, InviteServer{Name: s.attr("name"), MachineIdentifier: s.attr("machineIdentifier")})
		}
		out = append(out, inv)
	}
	return out, nil
}

// ServerSections is GET /api/servers/{machineId}: the sections a share can
// name, each with the id plex.tv gives it.
func (c *Client) ServerSections(ctx context.Context, machineID string) ([]Section, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/servers/"+url.PathEscape(machineID), nil, nil, "application/xml")
	if err != nil {
		return nil, err
	}
	return sectionsIn(body)
}

// SharedServer is GET /api/servers/{machineId}/shared_servers/{shareID}:
// the server's sections, those the share holds marked Shared.
func (c *Client) SharedServer(ctx context.Context, machineID string, shareID int64) ([]Section, error) {
	body, err := c.do(ctx, http.MethodGet, sharePath(machineID, shareID), nil, nil, "application/xml")
	if err != nil {
		return nil, err
	}
	return sectionsIn(body)
}

func sectionsIn(body []byte) ([]Section, error) {
	root, err := parseXML(body)
	if err != nil {
		return nil, err
	}
	var out []Section
	for _, s := range root.find("Section") {
		out = append(out, sectionOf(s))
	}
	return out, nil
}

func sharePath(machineID string, shareID int64) string {
	return "/api/servers/" + url.PathEscape(machineID) + "/shared_servers/" + strconv.FormatInt(shareID, 10)
}

func flagStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// Invite is POST /api/servers/{machineId}/shared_servers, as plexapi's
// inviteFriend sends it.
func (c *Client) Invite(ctx context.Context, machineID string, req InviteRequest) error {
	shared := map[string]any{"library_section_ids": nonNil(req.SectionIDs)}
	if req.UserID != 0 {
		shared["invited_id"] = req.UserID
	} else {
		shared["invited_email"] = req.Email
	}
	body := map[string]any{
		"server_id":     machineID,
		"shared_server": shared,
		"sharing_settings": map[string]any{
			"allowSync":         flagStr(req.Settings.AllowSync),
			"allowCameraUpload": flagStr(req.Settings.AllowCameraUpload),
			"allowChannels":     flagStr(req.Settings.AllowChannels),
			"filterMovies":      req.Settings.Movies.Encode(),
			"filterTelevision":  req.Settings.Television.Encode(),
			"filterMusic":       req.Settings.Music.Encode(),
		},
	}
	_, err := c.doJSON(ctx, http.MethodPost, "/api/servers/"+url.PathEscape(machineID)+"/shared_servers", body)
	return err
}

// UpdateSections is PUT .../shared_servers/{shareID}: the sections the
// share holds.
func (c *Client) UpdateSections(ctx context.Context, machineID string, shareID int64, sectionIDs []int64) error {
	body := map[string]any{
		"server_id":     machineID,
		"shared_server": map[string]any{"library_section_ids": nonNil(sectionIDs)},
	}
	_, err := c.doJSON(ctx, http.MethodPut, sharePath(machineID, shareID), body)
	return err
}

func nonNil(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}

// UpdateSettings is PUT /api/v2/sharings/{userID}: the user's features and
// filters, all six sent.
func (c *Client) UpdateSettings(ctx context.Context, userID int64, s Settings) error {
	q := url.Values{
		"allowSync":         {flagStr(s.AllowSync)},
		"allowCameraUpload": {flagStr(s.AllowCameraUpload)},
		"allowChannels":     {flagStr(s.AllowChannels)},
		"filterMovies":      {s.Movies.Encode()},
		"filterTelevision":  {s.Television.Encode()},
		"filterMusic":       {s.Music.Encode()},
	}
	_, err := c.do(ctx, http.MethodPut, "/api/v2/sharings/"+strconv.FormatInt(userID, 10), q, nil, "application/json")
	return err
}

// RemoveShare is DELETE .../shared_servers/{shareID}.
func (c *Client) RemoveShare(ctx context.Context, machineID string, shareID int64) error {
	_, err := c.do(ctx, http.MethodDelete, sharePath(machineID, shareID), nil, nil, "application/xml")
	return err
}

// CancelInvite is DELETE /api/invites/requested/{id}?friend=&server=&home=,
// the flags as the invite carries them.
func (c *Client) CancelInvite(ctx context.Context, inv Invite) error {
	q := url.Values{
		"friend": {flagStr(inv.Friend)}, "server": {flagStr(inv.Server)}, "home": {flagStr(inv.Home)},
	}
	_, err := c.do(ctx, http.MethodDelete, "/api/invites/requested/"+strconv.FormatInt(inv.ID, 10), q, nil, "application/xml")
	return err
}

// Owner is the account's username (GET /api/v2/user).
func (c *Client) Owner(ctx context.Context) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/user", nil, nil, "application/json")
	if err != nil {
		return "", err
	}
	var out struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("plex.tv: decode owner: %w", err)
	}
	return out.Username, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.do(ctx, method, path, nil, bytes.NewReader(b), "application/xml")
}

// do makes one request and returns the body of a 2xx answer.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body io.Reader, accept string) ([]byte, error) {
	base := c.BaseURL
	if base == "" {
		base = DefaultPlexTV
	}
	u := strings.TrimRight(base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-Plex-Product", "cluster-plex")
	if c.ClientID != "" {
		req.Header.Set("X-Plex-Client-Identifier", c.ClientID)
	}
	if c.Token != nil {
		if t := c.Token(); t != "" {
			req.Header.Set("X-Plex-Token", t)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex.tv %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("plex.tv %s %s: read: %w", method, path, err)
	}
	if len(answer) > maxBody {
		return nil, fmt.Errorf("plex.tv %s %s: response too large", method, path)
	}
	if resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(answer))
		if len(snippet) > 256 {
			snippet = snippet[:256] + "…"
		}
		return nil, &StatusError{Method: method, Path: path, Status: resp.StatusCode, Body: snippet}
	}
	return answer, nil
}
