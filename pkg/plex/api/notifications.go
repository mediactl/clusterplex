package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ActivityNotification is one of PMS's activity events on its notification
// stream: an activity started, updated (its progress) or ended.
type ActivityNotification struct {
	Event    string   `json:"event"`
	UUID     string   `json:"uuid"`
	Activity Activity `json:"Activity"`
}

// The events an ActivityNotification carries.
const (
	ActivityStarted = "started"
	ActivityUpdated = "updated"
	ActivityEnded   = "ended"
)

// Notifications opens PMS's notification stream
// (/:/eventsource/notifications) for the given filters, "activity" or
// "timeline" say; the caller reads the server-sent events from the body
// and closes it. The stream stays open, so no client timeout applies.
func (c *Client) Notifications(ctx context.Context, filters ...string) (io.ReadCloser, error) {
	q := url.Values{}
	if len(filters) > 0 {
		q.Set("filters", strings.Join(filters, ","))
	}
	req, hc, err := c.request(ctx, http.MethodGet, "/:/eventsource/notifications", q, http.Header{"Accept": {"text/event-stream"}}, nil)
	if err != nil {
		return nil, err
	}
	stream := &http.Client{Transport: hc.Transport}
	resp, err := stream.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, statusError(http.MethodGet, "/:/eventsource/notifications", resp, body)
	}
	return resp.Body, nil
}

// ReadActivities reads a notification stream and calls fn for each activity
// event, in order, until the stream ends or fails. Other events (pings,
// timelines) are skipped.
func ReadActivities(r io.Reader, fn func(ActivityNotification)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			event = ""
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:") && event == "activity":
			var msg struct {
				ActivityNotification ActivityNotification `json:"ActivityNotification"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &msg) != nil {
				continue
			}
			fn(msg.ActivityNotification)
		}
	}
	return sc.Err()
}
