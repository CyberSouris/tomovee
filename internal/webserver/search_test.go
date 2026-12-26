package webserver

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

type search_event struct {
	Event   string
	Source  string        `json:"source"`
	Results []search_item `json:"results"`
	Error   string        `json:"error"`
}

// parse_search_events decodes the SSE events emitted by /api/v1/search,
// ignoring comment/keepalive lines.
func parse_search_events(t *testing.T, body string) []search_event {
	t.Helper()
	var events []search_event
	for _, block := range strings.Split(body, "\n\n") {
		var event search_event
		has_data := false
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				event.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				has_data = true
				must_no_err(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event), "decode search event")
			}
		}
		if has_data {
			events = append(events, event)
		}
	}
	return events
}

// read_search_event reads one SSE event from a live streaming response.
func read_search_event(t *testing.T, r *bufio.Reader) search_event {
	t.Helper()
	var event search_event
	has_data := false
	for {
		line, err := r.ReadString('\n')
		must_no_err(t, err, "read search SSE line")
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event.Event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			has_data = true
			must_no_err(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event), "decode search event")
		case line == "" && has_data:
			return event
		}
	}
}

func search_event_results(events []search_event) []search_item {
	var items []search_item
	for _, ev := range events {
		items = append(items, ev.Results...)
	}
	return items
}

// dedupe_search_results mirrors the web UI's suggestion deduplication by
// title and year, keeping the first suggestion emitted for each key.
func dedupe_search_results(items []search_item) []search_item {
	var out []search_item
	for _, it := range items {
		if search_item_has(out, it.Title, it.Year) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// blocking_local emits the title lookup right away and holds the aka lookup
// until ctx is cancelled or release is closed, so tests can verify that both
// queries run independently and that the pending one is cancellable.
type blocking_local struct {
	title_hit matcher.Offline_candidate
	aka_hit   matcher.Offline_candidate
	release   chan struct{}
	cancelled chan struct{}
}

func (*blocking_local) Search(context.Context, string, int, scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return nil, nil
}

func (b *blocking_local) Search_titles(_ context.Context, _ string, _ int, _ scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return []matcher.Offline_candidate{b.title_hit}, nil
}

func (b *blocking_local) Search_akas(ctx context.Context, _ string, _ int, _ scanner.Media_type) ([]matcher.Offline_candidate, error) {
	select {
	case <-b.release:
		return []matcher.Offline_candidate{b.aka_hit}, nil
	case <-ctx.Done():
		close(b.cancelled)
		return nil, ctx.Err()
	}
}

func Test_search_streams_partial_results_before_the_other_query(t *testing.T) {
	local := &blocking_local{
		title_hit: matcher.Offline_candidate{Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Matched_title: "The Matrix"},
		aka_hit:   matcher.Offline_candidate{Imdb_id: "tt9999999", Title: "Alternate", Year: 1999, Matched_title: "Alter Ego"},
		release:   make(chan struct{}),
		cancelled: make(chan struct{}),
	}
	server, _ := new_test_server_with(t, nil, local)
	http_server := httptest.NewServer(server.Handler())
	defer http_server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, http_server.URL+"/api/v1/search?q=matrix&media_type=movie", http.NoBody)
	must_no_err(t, err, "new request")
	resp, err := http.DefaultClient.Do(req)
	must_no_err(t, err, "start search")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	// The first batch must arrive without waiting for the aka query.
	first := read_search_event(t, bufio.NewReader(resp.Body))
	if first.Event != "results" || len(first.Results) != 1 || first.Results[0].Imdb_id != "tt0133093" {
		t.Fatalf("first event = %+v, want the primary/original title match", first)
	}

	// Picking a candidate cancels the request; the pending aka query must stop.
	cancel()
	select {
	case <-local.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("pending aka query was not cancelled")
	}
}

func Test_search_streams_both_lookups_when_nothing_is_picked(t *testing.T) {
	local := &blocking_local{
		title_hit: matcher.Offline_candidate{Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Matched_title: "The Matrix"},
		aka_hit:   matcher.Offline_candidate{Imdb_id: "tt9999999", Title: "Alternate", Year: 1999, Matched_title: "Alter Ego"},
		release:   make(chan struct{}),
		cancelled: make(chan struct{}),
	}
	server, _ := new_test_server_with(t, nil, local)
	http_server := httptest.NewServer(server.Handler())
	defer http_server.Close()

	resp, err := http.Get(http_server.URL + "/api/v1/search?q=matrix")
	must_no_err(t, err, "start search")
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)

	first := read_search_event(t, reader)
	if first.Event != "results" || len(first.Results) != 1 || first.Results[0].Imdb_id != "tt0133093" {
		t.Fatalf("first event = %+v, want the primary/original title match", first)
	}
	close(local.release)

	second := read_search_event(t, reader)
	if second.Event != "results" || len(second.Results) != 1 ||
		second.Results[0].Imdb_id != "tt9999999" || second.Results[0].Matched_title != "Alter Ego" {
		t.Fatalf("second event = %+v, want the aka match", second)
	}
	last := read_search_event(t, reader)
	if last.Event != "done" {
		t.Errorf("last event = %+v, want done", last)
	}
}
