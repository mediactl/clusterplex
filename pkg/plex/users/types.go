package users

import (
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The resources, read as unstructured: cluster-plex imports none of
// clustarr's code.
var (
	UserGVR    = schema.GroupVersionResource{Group: "catalog.clustarr.io", Version: "v1alpha1", Resource: "plexusers"}
	SharingGVR = schema.GroupVersionResource{Group: "catalog.clustarr.io", Version: "v1alpha1", Resource: "plexsharings"}
)

const (
	// Finalizer is cluster-plex's on every PlexUser: it removes the share,
	// or cancels the pending invite, before the resource goes.
	Finalizer = "clusterplex.io/plex-user"
	// FieldManager is the server-side apply manager of the finalizer and
	// the status.
	FieldManager = "cluster-plex"
)

// PlexUser states (clustarr's PlexUserState).
const (
	StateInvited  = "Invited"
	StateActive   = "Active"
	StateExpired  = "Expired"
	StateDeclined = "Declined"
	StateRemoved  = "Removed"
	StateFailed   = "Failed"
)

// The Synced condition's reasons.
const (
	ReasonSynced          = "Synced"
	ReasonInvited         = "Invited"
	ReasonExpired         = "Expired"
	ReasonDeclined        = "Declined"
	ReasonRemoved         = "Removed"
	ReasonLibraryNotFound = "LibraryNotFound"
	ReasonRefused         = "Refused"
	ReasonPlexUnavailable = "PlexUnavailable"
)

// Healthy is a reason that reads Synced=True.
func Healthy(reason string) bool {
	switch reason {
	case ReasonSynced, ReasonInvited, ReasonExpired:
		return true
	}
	return false
}

const (
	conditionSynced     = "Synced"
	maxConditionMessage = 32768
	// The CRDs' list caps.
	maxLibraries = 64
	maxRatings   = 64
	maxLabels    = 128
	maxUnmanaged = 200
)

// Restrictions and Share mirror clustarr's PlexRestrictions and PlexShare.
type Restrictions struct {
	Movies     *Filter `json:"movies,omitempty"`
	Television *Filter `json:"television,omitempty"`
	Music      *Filter `json:"music,omitempty"`
}

// Share is what a person sees of the server.
type Share struct {
	Libraries         []string      `json:"libraries,omitempty"`
	AllowDownloads    bool          `json:"allowDownloads,omitempty"`
	AllowLiveTV       bool          `json:"allowLiveTV,omitempty"`
	AllowCameraUpload bool          `json:"allowCameraUpload,omitempty"`
	Restrictions      *Restrictions `json:"restrictions,omitempty"`
}

// Spec is PlexUser's spec.
type Spec struct {
	Account string       `json:"account"`
	Share   Share        `json:"share,omitempty"`
	Expires *metav1.Time `json:"expires,omitempty"`
	Invite  string       `json:"invite,omitempty"`
}

// SpecOf reads a PlexUser's spec.
func SpecOf(u *unstructured.Unstructured) (Spec, error) {
	var s Spec
	raw, _, _ := unstructured.NestedMap(u.Object, "spec")
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &s); err != nil {
		return s, fmt.Errorf("read spec: %w", err)
	}
	if strings.TrimSpace(s.Account) == "" {
		return s, fmt.Errorf("spec.account is empty")
	}
	return s, nil
}

// settings are the share's features and filters as plex.tv keeps them.
func (s Share) settings() Settings {
	set := Settings{AllowSync: s.AllowDownloads, AllowCameraUpload: s.AllowCameraUpload, AllowChannels: s.AllowLiveTV}
	if r := s.Restrictions; r != nil {
		if r.Movies != nil {
			set.Movies = *r.Movies
		}
		if r.Television != nil {
			set.Television = *r.Television
		}
		if r.Music != nil {
			set.Music = Filter{AllowLabels: r.Music.AllowLabels, ExcludeLabels: r.Music.ExcludeLabels}
		}
	}
	return set
}

// equal reports whether plex.tv holds these settings for s.
func (s Settings) equal(o Settings) bool {
	return s.AllowSync == o.AllowSync && s.AllowCameraUpload == o.AllowCameraUpload && s.AllowChannels == o.AllowChannels &&
		s.Movies.Equal(&o.Movies) && s.Television.Equal(&o.Television) && s.Music.Equal(&o.Music)
}

// settingsOf are the settings a plex.tv user holds.
func settingsOf(u User) Settings {
	return Settings{
		AllowSync: u.AllowSync, AllowCameraUpload: u.AllowCameraUpload, AllowChannels: u.AllowChannels,
		Movies: ParseFilter(u.FilterMovies), Television: ParseFilter(u.FilterTelevision), Music: ParseFilter(u.FilterMusic),
	}
}

// shareOf is the Share Plex holds: the sections' titles and the settings.
func shareOf(titles []string, s Settings) Share {
	sh := Share{Libraries: titles, AllowDownloads: s.AllowSync, AllowLiveTV: s.AllowChannels, AllowCameraUpload: s.AllowCameraUpload}
	r := &Restrictions{}
	for _, f := range []struct {
		dst *(*Filter)
		src Filter
	}{{&r.Movies, s.Movies}, {&r.Television, s.Television}, {&r.Music, s.Music}} {
		if !f.src.Empty() {
			c := f.src
			*f.dst = &c
		}
	}
	if r.Movies != nil || r.Television != nil || r.Music != nil {
		sh.Restrictions = r
	}
	return sh
}

// UserLibrary is a library a share holds with the ratings the user sees.
type UserLibrary struct {
	Title   string   `json:"title"`
	Type    string   `json:"type,omitempty"`
	Ratings []string `json:"ratings,omitempty"`
}

// UserStatus is PlexUser's status, which cluster-plex writes whole.
type UserStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	State              string             `json:"state,omitempty"`
	ID                 int64              `json:"id,omitempty"`
	Username           string             `json:"username,omitempty"`
	Title              string             `json:"title,omitempty"`
	Email              string             `json:"email,omitempty"`
	Thumb              string             `json:"thumb,omitempty"`
	Home               bool               `json:"home,omitempty"`
	InvitedAt          *metav1.Time       `json:"invitedAt,omitempty"`
	InvitedGeneration  int64              `json:"invitedGeneration,omitempty"`
	LastSeenAt         *metav1.Time       `json:"lastSeenAt,omitempty"`
	Libraries          []UserLibrary      `json:"libraries,omitempty"`
	Observed           *Share             `json:"observed,omitempty"`
	LastSyncedAt       *metav1.Time       `json:"lastSyncedAt,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// StatusOf is what a resource's status recorded; a status that does not
// read is none.
func StatusOf[T any](u *unstructured.Unstructured) T {
	var s T
	raw, _, _ := unstructured.NestedMap(u.Object, "status")
	_ = runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &s)
	return s
}

// Verdict is how a sync ended: the Synced condition's reason and message.
type Verdict struct {
	Reason  string
	Message string
}

// ServerIdentity, Library status and unmanaged rows mirror PlexSharing's.
type ServerIdentity struct {
	Name              string `json:"name,omitempty"`
	MachineIdentifier string `json:"machineIdentifier,omitempty"`
}

// LibraryStatus is PlexLibrary.
type LibraryStatus struct {
	Key     string   `json:"key"`
	ID      int64    `json:"id,omitempty"`
	Title   string   `json:"title"`
	Type    string   `json:"type"`
	Ratings []string `json:"ratings,omitempty"`
	Labels  []string `json:"labels,omitempty"`
}

// UnmanagedUser is PlexUnmanagedUser.
type UnmanagedUser struct {
	ID       int64  `json:"id,omitempty"`
	Username string `json:"username,omitempty"`
	Title    string `json:"title,omitempty"`
	Email    string `json:"email,omitempty"`
	Thumb    string `json:"thumb,omitempty"`
	Home     bool   `json:"home,omitempty"`
	State    string `json:"state"`
	Share    Share  `json:"share"`
}

// SharingStatus is PlexSharing's status.
type SharingStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Server             *ServerIdentity    `json:"server,omitempty"`
	Owner              string             `json:"owner,omitempty"`
	Libraries          []LibraryStatus    `json:"libraries,omitempty"`
	Unmanaged          []UnmanagedUser    `json:"unmanaged,omitempty"`
	LastSyncedAt       *metav1.Time       `json:"lastSyncedAt,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

func capped[T any](s []T, n int) []T {
	if len(s) > n {
		return slices.Clone(s[:n])
	}
	return s
}
