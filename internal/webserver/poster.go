package webserver

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/poster_cache"
	"github.com/cybersouris/tomovee/internal/thumbnail"
	"github.com/cybersouris/tomovee/internal/tmdb"
)

// handle_poster serves a catalog entry's poster from the local cache,
// downloading it on demand and falling back to a TMDB redirect.
func (s *Server) handle_poster(w http.ResponseWriter, r *http.Request) {
	id, ok := path_id(r)
	if !ok {
		write_error(w, http.StatusBadRequest, "invalid catalog id")
		return
	}
	entry, err := s.store.Get_catalog_entry(r.Context(), id)
	if err != nil {
		s.internal_error(w, err, "load catalog entry for poster")
		return
	}
	if entry == nil {
		write_error(w, http.StatusNotFound, "no poster available")
		return
	}
	if entry.Poster_path == "" || thumbnail.Is_local(entry.Poster_path) {
		if !s.ensure_frame_poster(r.Context(), id, entry) {
			write_error(w, http.StatusNotFound, "no poster available")
			return
		}
		entry, err = s.store.Get_catalog_entry(r.Context(), id)
		if err != nil {
			s.internal_error(w, err, "load catalog entry for poster")
			return
		}
		if entry == nil || entry.Poster_path == "" {
			write_error(w, http.StatusNotFound, "no poster available")
			return
		}
	}
	if thumbnail.Is_local(entry.Poster_path) {
		local := thumbnail.Local_path(s.cfg.Poster_cache_dir, id)
		if info, err := os.Stat(local); err == nil && !info.IsDir() {
			http.ServeFile(w, r, local)
			return
		}
		write_error(w, http.StatusNotFound, "no poster available")
		return
	}

	if s.posters != nil {
		local, err := s.posters.Ensure(r.Context(), id, entry.Poster_path)
		if err == nil {
			http.ServeFile(w, r, local)
			return
		}
		if !errors.Is(err, poster_cache.Err_no_poster) {
			s.logger.Warn("poster download failed", "entry", id, "error", err)
		}
	} else {
		local := filepath.Join(s.cfg.Poster_cache_dir, poster_file_name(id, entry.Poster_path))
		if info, err := os.Stat(local); err == nil && !info.IsDir() {
			http.ServeFile(w, r, local)
			return
		}
	}
	http.Redirect(w, r, tmdb.Poster_url(entry.Poster_path, "w500"), http.StatusFound)
}

func (s *Server) handle_poster_prune(w http.ResponseWriter, r *http.Request) {
	if s.posters == nil {
		write_error(w, http.StatusServiceUnavailable, "poster cache is not configured")
		return
	}
	referenced, err := s.store.List_poster_refs(r.Context())
	if err != nil {
		s.internal_error(w, err, "list poster references")
		return
	}
	removed, err := s.posters.Prune(referenced)
	if err != nil {
		s.internal_error(w, err, "prune poster cache")
		return
	}
	write_json(w, http.StatusOK, map[string]int{"removed": removed})
}

func poster_file_name(id int64, poster_path string) string {
	return itoa(id) + filepath.Ext(poster_path)
}

// ensure_frame_poster recovers a missing generated frame poster for the
// entry from its media file. It only runs for entries without online
// artwork, adopts the frame file when it exists on disk even though the
// entry does not reference it, and attempts an extraction at most once per
// process, so a media file that ffmpeg cannot read (a missing decoder, say)
// does not cost one ffmpeg run per poster request.
func (s *Server) ensure_frame_poster(ctx context.Context, id int64, entry *database.Catalog_entry) bool {
	if entry.Poster_path != "" && !thumbnail.Is_local(entry.Poster_path) {
		// The entry has an online poster; there is nothing to recover.
		return true
	}
	local := thumbnail.Local_path(s.cfg.Poster_cache_dir, id)
	if info, err := os.Stat(local); err == nil && !info.IsDir() {
		// The frame file exists on disk even though the entry does not
		// reference it (the cache survived a reset, or the marker was
		// never saved).
		if entry.Poster_path != thumbnail.Local_marker {
			entry.Poster_path = thumbnail.Local_marker
			if err := s.store.Update_catalog_entry(ctx, id, *entry); err != nil {
				s.logger.Debug("poster: save frame poster path failed", "entry", id, "error", err)
			}
		}
		return true
	}
	if !s.frame_attempt.CompareAndSwap(id, struct{}{}, struct{}{}) {
		return false
	}
	versions, err := s.frame_versions(ctx, id, entry)
	if err != nil || len(versions) == 0 {
		s.logger.Debug("poster: no media file to recover a frame poster for", "entry", id)
		return false
	}
	version := versions[0]
	path, err := s.version_file_path(ctx, version)
	if err != nil || path == "" {
		s.logger.Debug("poster: media file path unavailable for frame recovery", "entry", id, "error", err)
		return false
	}
	if err := thumbnail.Extract(ctx, path, version.Duration_seconds, local); err != nil {
		s.logger.Debug("poster: frame recovery failed", "entry", id, "path", path, "error", err)
		return false
	}
	entry.Poster_path = thumbnail.Local_marker
	if err := s.store.Update_catalog_entry(ctx, id, *entry); err != nil {
		s.logger.Debug("poster: save frame poster path failed", "entry", id, "error", err)
		return false
	}
	return true
}

// frame_versions returns the media files of the entry, preferring the
// largest, so any episode works as a frame source.
func (s *Server) frame_versions(ctx context.Context, id int64, entry *database.Catalog_entry) ([]database.Version, error) {
	if entry.Media_type == "series" {
		return s.store.List_versions_for_series_entry(ctx, id)
	}
	return s.store.List_versions_for_entry(ctx, id)
}
