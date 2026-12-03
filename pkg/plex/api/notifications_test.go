package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixture is PMS 1.43.5.11079's own stream (?filters=activity, recorded
// 2026-12-02), with a timeline event the reader must skip put in.
func TestReadActivitiesReadsPMSsOwnStream(t *testing.T) {
	f, err := os.Open("testdata/activity-notifications.sse")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	var got []ActivityNotification
	require.NoError(t, ReadActivities(f, func(n ActivityNotification) { got = append(got, n) }))
	require.Len(t, got, 3, "the pings and the timeline are skipped")
	assert.Equal(t, ActivityStarted, got[0].Event)
	assert.Equal(t, "1f55dc2d-f431-48a1-b0ab-5d7cee56ccbd", got[0].UUID)
	assert.Equal(t, "1f55dc2d-f431-48a1-b0ab-5d7cee56ccbd", got[0].Activity.UUID)
	assert.Equal(t, "provider.subscriptions.process", got[0].Activity.Type)
	assert.Equal(t, ActivityEnded, got[1].Event)
	assert.Equal(t, 100, got[1].Activity.Progress)
}

func TestNotificationsAsksForTheFiltersWithTheToken(t *testing.T) {
	var asked *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r
		if r.URL.Path != "/:/eventsource/notifications" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("event: ping\ndata: {}\n\n"))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: func() string { return "tok" }}
	body, err := c.Notifications(t.Context(), "activity")
	require.NoError(t, err)
	require.NoError(t, body.Close())
	assert.Equal(t, "activity", asked.URL.Query().Get("filters"))
	assert.Equal(t, "tok", asked.Header.Get("X-Plex-Token"))
	assert.Equal(t, "text/event-stream", asked.Header.Get("Accept"))

	c.BaseURL = srv.URL + "/nowhere"
	_, err = c.Notifications(t.Context(), "activity")
	require.ErrorIs(t, err, ErrNotFound)
}
