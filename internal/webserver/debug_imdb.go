package webserver

import (
	"context"
	"net/http"

	"github.com/cybersouris/tomovee/internal/imdb_datasets"
	"github.com/cybersouris/tomovee/internal/scanner"
)

// debug_imdb_setting is the persisted settings key that enables the debug
// IMDb dataset search API from the web UI.
const debug_imdb_setting = "debug_imdb_search"

// debug_imdb_hit is one local IMDb dataset match returned by the debug API.
type debug_imdb_hit struct {
	Imdb_id       string   `json:"imdb_id"`
	Title         string   `json:"title"`
	Matched_title string   `json:"matched_title,omitempty"`
	Year          int      `json:"year"`
	Media_type    string   `json:"media_type"`
	Genres        []string `json:"genres,omitempty"`
}

// debug_imdb_search_response is the JSON payload of the debug search.
type debug_imdb_search_response struct {
	Query   string           `json:"query"`
	Results []debug_imdb_hit `json:"results"`
}

// debug_imdb_enabled reports whether the debug IMDb dataset search API has
// been enabled through the web UI settings.
func (s *Server) debug_imdb_enabled(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	value, ok, err := s.store.Config_get(ctx, debug_imdb_setting)
	if err != nil || !ok {
		return false
	}
	return value == "true"
}

// debug_media_types returns the media types to search: the requested type,
// or both when no type is requested.
func debug_media_types(raw string) []scanner.Media_type {
	switch raw {
	case "movie":
		return []scanner.Media_type{scanner.Movie}
	case "series":
		return []scanner.Media_type{scanner.Series}
	default:
		return []scanner.Media_type{scanner.Movie, scanner.Series}
	}
}

// offline_index returns the local IMDb index behind src when the source
// exposes it.
func offline_index(src any) (*imdb_datasets.Index, bool) {
	provider, ok := src.(interface {
		Index() *imdb_datasets.Index
	})
	if !ok {
		return nil, false
	}
	return provider.Index(), true
}

// debug_type_matches reports whether a result of the requested media type
// passes the optional type filter.
func debug_type_matches(raw string, kind scanner.Media_type) bool {
	switch raw {
	case "movie":
		return kind == scanner.Movie
	case "series":
		return kind == scanner.Series
	default:
		return true
	}
}

// debug_media_type_name names a media type for JSON responses.
func debug_media_type_name(kind scanner.Media_type) string {
	if kind == scanner.Series {
		return "series"
	}
	return "movie"
}

// handle_debug_imdb_search searches the local IMDb dataset (the offline
// index built from the IMDb dataset exports) for a query. The query is
// looked up as a title (primary/original) and as an alternative title, so
// the endpoint can be used to check whether a title or aka is present in
// the dataset. It is a debug API: it responds 404 until it is enabled in
// the Settings page.
func (s *Server) handle_debug_imdb_search(w http.ResponseWriter, r *http.Request) {
	if !s.debug_imdb_enabled(r.Context()) {
		write_error(w, http.StatusNotFound, "debug imdb search is disabled; enable it in Settings")
		return
	}
	query := r.URL.Query().Get("q")
	if query == "" {
		write_error(w, http.StatusBadRequest, "missing q")
		return
	}
	if s.matcher == nil {
		write_error(w, http.StatusServiceUnavailable, "no offline imdb dataset is loaded")
		return
	}
	src := s.matcher.Offline_source()
	if src == nil {
		write_error(w, http.StatusServiceUnavailable, "no offline imdb dataset is loaded")
		return
	}
	var hits []debug_imdb_hit
	if index, ok := offline_index(src); ok && index != nil {
		results := index.Search_contains(r.Context(), query)
		for _, result := range results {
			if !debug_type_matches(r.URL.Query().Get("type"), result.Media_type) {
				continue
			}
			hits = append(hits, debug_imdb_hit{
				Imdb_id:       result.Id,
				Title:         result.Title,
				Matched_title: result.Matched_title,
				Year:          result.Year,
				Media_type:    debug_media_type_name(result.Media_type),
				Genres:        result.Genres,
			})
		}
	} else {
		for _, want := range debug_media_types(r.URL.Query().Get("type")) {
			results, err := src.Search(r.Context(), query, 0, want)
			if err != nil {
				s.internal_error(w, err, "search offline imdb dataset")
				return
			}
			for _, result := range results {
				hits = append(hits, debug_imdb_hit{
					Imdb_id:       result.Imdb_id,
					Title:         result.Title,
					Matched_title: result.Matched_title,
					Year:          result.Year,
					Media_type:    debug_media_type_name(result.Media_type),
					Genres:        result.Genres,
				})
			}
		}
	}
	write_json(w, http.StatusOK, debug_imdb_search_response{Query: query, Results: hits})
}
