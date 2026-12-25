package webserver

import (
	"net/http"
	"strings"

	"github.com/cybersouris/tomovee/internal/library_search"
)

// default_library_suggestions is the number of autocomplete hits returned when
// the caller does not specify a limit.
const default_library_suggestions = 8

// handle_library_search answers autocomplete for the header search bar. It
// searches only the user's own library — filenames, matched titles, and the aka
// titles of matched entries — never the IMDb dataset or TMDB catalog.
func (s *Server) handle_library_search(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		write_error(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	if s.library_search == nil {
		write_json(w, http.StatusOK, map[string]any{"suggestions": []library_search.Suggestion{}})
		return
	}
	limit := int_query(r, "limit")
	if limit <= 0 {
		limit = default_library_suggestions
	}
	suggestions, err := s.library_search.Autocomplete(r.Context(), query, limit)
	if err != nil {
		s.internal_error(w, err, "library autocomplete")
		return
	}
	if suggestions == nil {
		suggestions = []library_search.Suggestion{}
	}
	write_json(w, http.StatusOK, map[string]any{"suggestions": suggestions})
}
