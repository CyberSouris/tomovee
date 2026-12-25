package webserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

// search_item is one candidate for manual matching. A candidate comes from
// either TMDB (Tmdb_id set) or the local IMDb index (Imdb_id set); a result
// can also carry both when the local entry is already linked to TMDB.
type search_item struct {
	Tmdb_id       int     `json:"tmdb_id"`
	Imdb_id       string  `json:"imdb_id,omitempty"`
	Media_type    string  `json:"media_type"`
	Title         string  `json:"title"`
	Year          int     `json:"year"`
	Overview      string  `json:"overview"`
	Poster_url    string  `json:"poster_url"`
	Vote_average  float64 `json:"vote_average"`
	Matched_title string  `json:"matched_title,omitempty"`
}

// max_search_results caps how many candidates each source contributes.
const max_search_results = 20

type search_batch struct {
	source string
	items  []search_item
	err    error
}

type sse_sender func(event string, payload any) bool

// handle_search streams manual-match candidates as each lookup completes. It
// runs the same lookups as the automatic matcher with the user's query instead
// of a filename hint: TMDB search (when configured), exact primary/original
// title matches, and exact alternative-title matches. Each completed lookup is
// sent as a "results" SSE event; cancelling the request (e.g. because the user
// picked a candidate) cancels any lookup still running.
func (s *Server) handle_search(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		write_error(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		write_error(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	local_ok := s.matcher != nil && s.matcher.Has_progressive_search()
	if s.metadata == nil && !local_ok {
		write_error(w, http.StatusServiceUnavailable, "search unavailable: no TMDB API key and no local IMDb index configured")
		return
	}
	media_type := search_media_type(r)
	year := int_query(r, "year")

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	send := func(event string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	batches := s.start_search_sources(ctx, query, year, media_type, local_ok)
	s.forward_search_batches(ctx, batches, send)
}

// start_search_sources launches every configured source concurrently and closes
// the returned channel once all of them have finished. Batches are emitted as
// soon as a source completes, without waiting for the others.
func (s *Server) start_search_sources(ctx context.Context, query string, year int, media_type string, local_ok bool) <-chan search_batch {
	var mu sync.Mutex
	emitted := make([]search_item, 0)
	add_unique := func(items []search_item) []search_item {
		mu.Lock()
		defer mu.Unlock()
		var fresh []search_item
		for _, it := range items {
			if search_item_has(emitted, it.Title, it.Year) {
				continue
			}
			emitted = append(emitted, it)
			fresh = append(fresh, it)
		}
		return fresh
	}

	ch := make(chan search_batch, 3)
	post := func(b search_batch) {
		select {
		case ch <- b:
		case <-ctx.Done():
		}
	}
	var wg sync.WaitGroup
	if s.metadata != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := s.search_tmdb(ctx, nil, media_type, query, year)
			if err != nil {
				post(search_batch{err: err})
				return
			}
			post(search_batch{source: "tmdb", items: add_unique(items)})
		}()
	}
	if local_ok {
		media := scanner.Movie
		if media_type == "series" {
			media = scanner.Series
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.matcher.Search_progressive(ctx, query, year, media, func(cands []matcher.Offline_candidate) {
				items := search_items_from_candidates(cands, media_type)
				if fresh := add_unique(items); len(fresh) > 0 {
					post(search_batch{source: "offline", items: fresh})
				}
			})
			if err != nil && ctx.Err() == nil {
				post(search_batch{err: err})
			}
		}()
	}
	go func() {
		wg.Wait()
		close(ch)
	}()
	return ch
}

// forward_search_batches writes each arrived batch as an SSE event until all
// sources finish or the client cancels the request.
func (s *Server) forward_search_batches(ctx context.Context, batches <-chan search_batch, send sse_sender) {
	for {
		select {
		case <-ctx.Done():
			return
		case batch, ok := <-batches:
			if !ok {
				send("done", map[string]any{})
				return
			}
			if batch.err != nil {
				s.logger.Warn("search source failed", "context", batch.source, "error", batch.err)
				if !send("error", map[string]any{"error": http.StatusText(http.StatusBadGateway)}) {
					return
				}
				continue
			}
			if len(batch.items) > 0 {
				if !send("results", map[string]any{"source": batch.source, "results": batch.items}) {
					return
				}
			}
		}
	}
}

// search_media_type restricts the query to one media type: anything but an
// explicit "series" searches movies.
func search_media_type(r *http.Request) string {
	if r.URL.Query().Get("media_type") == "series" {
		return "series"
	}
	return "movie"
}

// search_tmdb returns TMDB suggestions for the requested media type.
func (s *Server) search_tmdb(ctx context.Context, items []search_item, media_type, query string, year int) ([]search_item, error) {
	if media_type == "series" {
		results, err := s.metadata.Search_tv(ctx, query, year)
		if err != nil {
			return items, err
		}
		for _, res := range results {
			if len(items) >= max_search_results {
				break
			}
			items = append(items, search_item{
				Tmdb_id: res.Id, Media_type: "series", Title: res.Name,
				Year: year_of(res.First_air_date), Overview: res.Overview,
				Poster_url: tmdb_poster_url(res.Poster_path), Vote_average: res.Vote_average,
			})
		}
		return items, nil
	}
	results, err := s.metadata.Search_movie(ctx, query, year)
	if err != nil {
		return items, err
	}
	for _, res := range results {
		if len(items) >= max_search_results {
			break
		}
		items = append(items, search_item{
			Tmdb_id: res.Id, Media_type: "movie", Title: res.Title,
			Year: year_of(res.Release_date), Overview: res.Overview,
			Poster_url: tmdb_poster_url(res.Poster_path), Vote_average: res.Vote_average,
		})
	}
	return items, nil
}

// search_items_from_candidates converts local IMDb candidates (including aka
// matches) into search suggestions.
func search_items_from_candidates(cands []matcher.Offline_candidate, media_type string) []search_item {
	out := make([]search_item, 0, len(cands))
	for _, cand := range cands {
		if len(out) >= max_search_results {
			break
		}
		out = append(out, search_item{
			Imdb_id:       cand.Imdb_id,
			Media_type:    media_type,
			Title:         cand.Title,
			Year:          cand.Year,
			Matched_title: cand.Matched_title,
		})
	}
	return out
}

// search_item_has reports whether items already carries a suggestion with the
// same title and year, so a local candidate that duplicates a TMDB hit for an
// already-linked filing is shown only once.
func search_item_has(items []search_item, title string, year int) bool {
	for _, it := range items {
		if it.Title == title && it.Year == year {
			return true
		}
	}
	return false
}

// year_of extracts the year from a "2001-01-01" style release or air date.
func year_of(date string) int {
	if len(date) < 4 {
		return 0
	}
	year, err := strconv.Atoi(date[:4])
	if err != nil || year <= 0 {
		return 0
	}
	return year
}

// tmdb_poster_url builds the small poster thumbnail used in suggestions.
func tmdb_poster_url(path string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/w92" + path
}
