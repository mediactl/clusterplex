package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mediactl/clusterplex/pkg/mediaproxy"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

type fakeSessions struct {
	live       []plexapi.LiveSession
	transcodes []string
	err        error
}

func (f fakeSessions) LiveSessions(context.Context) ([]plexapi.LiveSession, error) {
	return f.live, f.err
}

func (f fakeSessions) TranscodeSessions(context.Context) ([]string, error) {
	return f.transcodes, f.err
}

func holds(t *testing.T, pms sessionLister, query string) int {
	t.Helper()
	rr := httptest.NewRecorder()
	(&holdsHandler{PMS: pms}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, mediaproxy.HoldsPath+query, nil))
	return rr.Code
}

// TestHoldsAnswersForThisPodsPlexOnly: a pod holds a live session its Plex
// lists, by the key PMS writes, and a transcode by its id; anything else
// is 404, so a proxy asking every pod finds the one.
func TestHoldsAnswersForThisPodsPlexOnly(t *testing.T) {
	pms := fakeSessions{
		live:       []plexapi.LiveSession{{Key: "/livetv/sessions/79290666-a30d"}},
		transcodes: []string{"b3ub8tqf"},
	}
	for query, want := range map[string]int{
		"?live=79290666-a30d": http.StatusOK,
		"?live=79290666":      http.StatusNotFound,
		"?transcode=b3ub8tqf": http.StatusOK,
		"?transcode=other":    http.StatusNotFound,
		"":                    http.StatusBadRequest,
		"?live=a&transcode=b": http.StatusBadRequest,
	} {
		assert.Equal(t, want, holds(t, pms, query), query)
	}
}

// TestHoldsSaysWhenPlexCannotBeAsked: an unanswered question is not a "no";
// the proxy treats it as unknown.
func TestHoldsSaysWhenPlexCannotBeAsked(t *testing.T) {
	assert.Equal(t, http.StatusBadGateway, holds(t, fakeSessions{err: errors.New("down")}, "?live=x"))
}
