package webserver

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/matcher"
)

type catalog_item struct {
	Id              int64    `json:"id"`
	Media_type      string   `json:"media_type"`
	Title           string   `json:"title"`
	Original_title  string   `json:"original_title"`
	Release_year    int      `json:"release_year"`
	Overview        string   `json:"overview"`
	Runtime_minutes int      `json:"runtime_minutes"`
	Rating          float64  `json:"rating"`
	Vote_count      int      `json:"vote_count"`
	Imdb_id         string   `json:"imdb_id"`
	Tmdb_id         int      `json:"tmdb_id"`
	Poster_url      string   `json:"poster_url"`
	Status          string   `json:"status"`
	Genres          []string `json:"genres"`
	// Candidates are the persisted automatic-match suggestions waiting for the
	// user to pick, only present for entries that stayed ambiguous.
	Candidates []candidate_item `json:"candidates,omitempty"`
}

type candidate_item struct {
	Tmdb_id       int     `json:"tmdb_id"`
	Imdb_id       string  `json:"imdb_id"`
	Title         string  `json:"title"`
	Matched_title string  `json:"matched_title,omitempty"`
	Year          int     `json:"year"`
	Media_type    string  `json:"media_type"`
	Score         float64 `json:"score"`
	Overview      string  `json:"overview"`
	Poster_path   string  `json:"poster_path"`
}

// candidate_items converts matcher candidates (no media type of their own)
// into the JSON views the UI renders in the picker.
func candidate_items(candidates []matcher.Candidate, media_type string) []candidate_item {
	views := make([]candidate_item, 0, len(candidates))
	for _, c := range candidates {
		views = append(views, candidate_item{
			Tmdb_id:       c.Tmdb_id,
			Imdb_id:       c.Imdb_id,
			Title:         c.Title,
			Matched_title: c.Matched_title,
			Year:          c.Year,
			Media_type:    media_type,
			Score:         c.Score,
			Overview:      c.Overview,
			Poster_path:   c.Poster_path,
		})
	}
	return views
}

// db_candidate_items converts persisted candidate rows into their JSON views.
func db_candidate_items(candidates []database.Candidate) []candidate_item {
	views := make([]candidate_item, 0, len(candidates))
	for _, c := range candidates {
		views = append(views, candidate_item{
			Tmdb_id:       c.Tmdb_id,
			Imdb_id:       c.Imdb_id,
			Title:         c.Title,
			Matched_title: c.Matched_title,
			Year:          c.Year,
			Media_type:    c.Media_type,
			Score:         c.Score,
			Overview:      c.Overview,
			Poster_path:   c.Poster_path,
		})
	}
	return views
}

type audio_item struct {
	Language string `json:"language"`
	Codec    string `json:"codec"`
	Channels int    `json:"channels"`
	Source   string `json:"source"`
}

type subtitle_item struct {
	Language string `json:"language"`
	Format   string `json:"format"`
	Source   string `json:"source"`
}

type version_item struct {
	Id                int64           `json:"id"`
	Library_name      string          `json:"library_name,omitempty"`
	File_path         string          `json:"file_path"`
	File_url          string          `json:"file_url"`
	Size_bytes        int64           `json:"size_bytes"`
	Duration_seconds  float64         `json:"duration_seconds"`
	Container         string          `json:"container"`
	Resolution_width  int             `json:"resolution_width"`
	Resolution_height int             `json:"resolution_height"`
	Resolution_label  string          `json:"resolution_label"`
	Video_codec       string          `json:"video_codec"`
	Hdr               bool            `json:"hdr"`
	Frame_rate        float64         `json:"frame_rate"`
	Bit_depth         int             `json:"bit_depth"`
	Audio             []audio_item    `json:"audio"`
	Subtitles         []subtitle_item `json:"subtitles"`
}

type episode_item struct {
	Id             int64          `json:"id"`
	Season_number  int            `json:"season_number"`
	Episode_number int            `json:"episode_number"`
	Title          string         `json:"title"`
	Overview       string         `json:"overview"`
	Airdate        string         `json:"airdate"`
	Is_special     bool           `json:"is_special"`
	Status         string         `json:"status"`
	Versions       []version_item `json:"versions"`
}

type series_item struct {
	First_air_date string `json:"first_air_date"`
	Last_air_date  string `json:"last_air_date"`
	Num_seasons    int    `json:"num_seasons"`
	Num_episodes   int    `json:"num_episodes"`
}

type detail_response struct {
	Entry    catalog_item   `json:"entry"`
	Series   *series_item   `json:"series"`
	Episodes []episode_item `json:"episodes"`
	Versions []version_item `json:"versions"`
}

// category_item is one folder in the browse grid. Kind separates the two
// artificial media-type folders (Movies, Series) from the genre folders, and
// Value is what a click feeds back into the catalog filter: a media type for
// "type", a genre name for "genre".
type category_item struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Value      string `json:"value"`
	Count      int    `json:"count"`
	Poster_url string `json:"poster_url"`
}

// latest_poster_url returns the poster URL of the most recently added entry
// matching filter, or "" when nothing (with a poster) matches. Sort "added"
// with Desc uses the entry's created_at, so "latest" means "added last".
func (s *Server) latest_poster_url(ctx context.Context, filter database.Catalog_filter) string {
	filter.Status = "matched"
	filter.Has_poster = true
	filter.Sort = "added"
	filter.Desc = true
	filter.Limit = 1
	entries, err := s.store.List_catalog_entries(ctx, filter)
	if err != nil || len(entries) == 0 {
		return ""
	}
	return "/api/v1/posters/" + itoa(entries[0].Id)
}

// handle_categories returns the browse folders: the two artificial media-type
// categories (Movies, Series) followed by one folder per genre. When filters
// are provided, counts reflect the filtered subset (so "inside" only shows
// relevant categories).
func (s *Server) handle_categories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filter := database.Catalog_filter{
		Media_type: r.URL.Query().Get("media_type"),
		Status:     r.URL.Query().Get("status"),
		Search:     r.URL.Query().Get("q"),
		Genres:     r.URL.Query()["genre"],
		Library:    r.URL.Query().Get("library"),
	}
	if filter.Status == "" {
		filter.Status = "matched"
	}

	categories := make([]category_item, 0)

	for _, kind := range []struct{ name, value string }{{"Movies", "movie"}, {"Series", "series"}} {
		// Once a media type is chosen, the other types are outside the subset,
		// so they are not offered as categories to descend into.
		if filter.Media_type != "" && filter.Media_type != kind.value {
			continue
		}
		f := filter
		f.Media_type = kind.value
		count, err := s.store.Count_catalog_entries(ctx, f)
		if err != nil {
			s.internal_error(w, err, "count "+kind.value+" entries")
			return
		}
		poster_f := f
		poster_f.Has_poster = true
		categories = append(categories, category_item{
			Key: "type:" + kind.value, Name: kind.name, Kind: "type", Value: kind.value, Count: count,
			Poster_url: s.latest_poster_url(ctx, poster_f),
		})
	}

	genres, err := s.store.Genre_counts_for_filter(ctx, filter)
	if err != nil {
		s.internal_error(w, err, "load genre counts")
		return
	}
	for _, genre := range genres {
		f := filter
		f.Genres = append(f.Genres, genre.Name)
		categories = append(categories, category_item{
			Key: "genre:" + genre.Name, Name: genre.Name, Kind: "genre", Value: genre.Name, Count: genre.Count,
			Poster_url: s.latest_poster_url(ctx, f),
		})
	}

	unmatched, err := s.store.Count_catalog_entries(ctx, database.Catalog_filter{Status: "needs_lookup"})
	if err != nil {
		s.internal_error(w, err, "count unmatched entries")
		return
	}
	write_json(w, http.StatusOK, map[string]any{
		"categories": categories,
		"unmatched":  unmatched,
	})
}

func (s *Server) handle_catalog_list(w http.ResponseWriter, r *http.Request) {
	filter := database.Catalog_filter{
		Media_type: r.URL.Query().Get("media_type"),
		Status:     r.URL.Query().Get("status"),
		Search:     r.URL.Query().Get("q"),
		Genres:     r.URL.Query()["genre"],
		Year:       int_query(r, "year"),
		Resolution: r.URL.Query().Get("resolution"),
		Language:   r.URL.Query().Get("language"),
		Sort:       r.URL.Query().Get("sort"),
		Desc:       r.URL.Query().Get("order") == "desc",
		Limit:      int_query(r, "limit"),
		Offset:     int_query(r, "offset"),
		Library:    r.URL.Query().Get("library"),
	}
	if filter.Limit <= 0 || filter.Limit > 500 {
		filter.Limit = 100
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	entries, err := s.store.List_catalog_entries(r.Context(), filter)
	if err != nil {
		s.internal_error(w, err, "list catalog entries")
		return
	}
	total, err := s.store.Count_catalog_entries(r.Context(), filter)
	if err != nil {
		s.internal_error(w, err, "count catalog entries")
		return
	}
	write_json(w, http.StatusOK, map[string]any{
		"total":   total,
		"count":   len(entries),
		"entries": catalog_items(entries),
	})
}

func (s *Server) handle_unmatched(w http.ResponseWriter, r *http.Request) {
	limit := int_query(r, "limit")
	offset := int_query(r, "offset")
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	filter := database.Catalog_filter{
		Status: "needs_lookup",
		Sort:   "added",
		Desc:   true,
		Limit:  limit,
		Offset: offset,
	}
	entries, err := s.store.List_catalog_entries(r.Context(), filter)
	if err != nil {
		s.internal_error(w, err, "list unmatched entries")
		return
	}
	total, err := s.store.Count_catalog_entries(r.Context(), filter)
	if err != nil {
		s.internal_error(w, err, "count unmatched entries")
		return
	}
	items := catalog_items(entries)
	s.attach_candidates(r.Context(), items)
	s.candidates_first(items)
	write_json(w, http.StatusOK, map[string]any{
		"total":   total,
		"count":   len(entries),
		"entries": items,
	})
}

// candidates_first stably reorders unmatched entries so those carrying a
// persisted candidate shortlist are listed before the rest, making the picks
// that need human attention easy to spot. The reorder is stable so each group
// keeps its original added-first order.
func (*Server) candidates_first(items []catalog_item) {
	has, rest := make([]catalog_item, 0, len(items)), make([]catalog_item, 0, len(items))
	for _, item := range items {
		if len(item.Candidates) > 0 {
			has = append(has, item)
		} else {
			rest = append(rest, item)
		}
	}
	copy(items, has)
	copy(items[len(has):], rest)
}

// attach_candidates fills every item's candidate shortlist from the store so
// entries with a persisted ambiguous-match list carry their picker data.
func (s *Server) attach_candidates(ctx context.Context, items []catalog_item) {
	if len(items) == 0 {
		return
	}
	ids := make([]int64, len(items))
	for i, item := range items {
		ids[i] = item.Id
	}
	by_entry, err := s.store.List_candidates_for_entries(ctx, ids)
	if err != nil {
		return
	}
	for i := range items {
		if list, ok := by_entry[items[i].Id]; ok {
			items[i].Candidates = db_candidate_items(list)
		}
	}
}

func (s *Server) handle_catalog_detail(w http.ResponseWriter, r *http.Request) {
	id, ok := path_id(r)
	if !ok {
		write_error(w, http.StatusBadRequest, "invalid catalog id")
		return
	}
	entry, err := s.store.Get_catalog_entry(r.Context(), id)
	if err != nil {
		s.internal_error(w, err, "load catalog entry")
		return
	}
	if entry == nil {
		write_error(w, http.StatusNotFound, "catalog entry not found")
		return
	}

	response := detail_response{
		Entry:    catalog_item_from(*entry),
		Episodes: []episode_item{},
		Versions: []version_item{},
	}
	if list, err := s.store.List_candidates(r.Context(), id); err == nil {
		response.Entry.Candidates = db_candidate_items(list)
	}
	if entry.Media_type == "series" {
		if meta, err := s.store.Get_series_metadata(r.Context(), id); err == nil && meta != nil {
			response.Series = &series_item{
				First_air_date: meta.First_air_date, Last_air_date: meta.Last_air_date,
				Num_seasons: meta.Num_seasons, Num_episodes: meta.Num_episodes,
			}
		}
		episodes, err := s.store.List_episodes(r.Context(), id)
		if err != nil {
			s.internal_error(w, err, "list episodes")
			return
		}
		for _, episode := range episodes {
			versions, _ := s.store.List_versions_for_episode(r.Context(), episode.Id)
			response.Episodes = append(response.Episodes, episode_item{
				Id: episode.Id, Season_number: episode.Season_number, Episode_number: episode.Episode_number,
				Title:    episode.Title,
				Status:   episode_status(versions),
				Versions: s.version_items(r.Context(), versions),
			})
		}
	} else {
		versions, err := s.store.List_versions_for_entry(r.Context(), id)
		if err != nil {
			s.internal_error(w, err, "list entry versions")
			return
		}
		response.Versions = s.version_items(r.Context(), versions)
	}
	if entry.Media_type == "series" {
		// Files the folder grouping could not turn into numbered episodes stay
		// attached to the show entry instead of an episode row. Surface them so
		// the episodes view can offer placing them by hand.
		versions, err := s.store.List_versions_for_entry(r.Context(), id)
		if err != nil {
			s.internal_error(w, err, "list unassigned series versions")
			return
		}
		response.Versions = s.version_items(r.Context(), versions)
	}
	write_json(w, http.StatusOK, response)
}

func (s *Server) version_items(ctx context.Context, versions []database.Version) []version_item {
	roots := make(map[int64]string)
	names := make(map[int64]string)
	if libraries, err := s.store.List_libraries(ctx); err == nil {
		for _, library := range libraries {
			roots[library.Id] = library.Path
			names[library.Id] = library.Name
		}
	}
	name_for := func(id int64) string {
		if name := names[id]; name != "" {
			return name
		}
		return "Unknown library"
	}
	items := make([]version_item, 0, len(versions))
	for _, version := range versions {
		audio, subtitles, _ := s.store.Version_tracks(ctx, version.Id)
		display_path := version.File_path
		if root := roots[version.Library_id]; root != "" {
			display_path = filepath.Join(root, display_path)
		}
		item := version_item{
			Id: version.Id, Library_name: name_for(version.Library_id), File_path: display_path, File_url: "/api/v1/versions/" + itoa(version.Id) + "/file",
			Size_bytes:       version.Size_bytes,
			Duration_seconds: version.Duration_seconds, Container: version.Container,
			Resolution_width: version.Resolution_width, Resolution_height: version.Resolution_height,
			Resolution_label: version.Resolution_label, Video_codec: version.Video_codec,
			Hdr: version.Hdr, Frame_rate: version.Frame_rate, Bit_depth: version.Bit_depth,
			Audio:     []audio_item{},
			Subtitles: []subtitle_item{},
		}
		for _, track := range audio {
			item.Audio = append(item.Audio, audio_item{
				Language: track.Language, Codec: track.Codec, Channels: track.Channels, Source: track.Source,
			})
		}
		for _, track := range subtitles {
			item.Subtitles = append(item.Subtitles, subtitle_item{
				Language: track.Language, Format: track.Format, Source: track.Source,
			})
		}
		items = append(items, item)
	}
	return items
}

func catalog_items(entries []database.Catalog_entry) []catalog_item {
	items := make([]catalog_item, 0, len(entries))
	for _, entry := range entries {
		items = append(items, catalog_item_from(entry))
	}
	return items
}

func catalog_item_from(entry database.Catalog_entry) catalog_item {
	genres := entry.Genres
	if genres == nil {
		genres = []string{}
	}
	item := catalog_item{
		Id: entry.Id, Media_type: entry.Media_type, Title: entry.Title,
		Release_year: entry.Release_year, Imdb_id: entry.Imdb_id,
		Tmdb_id: entry.Tmdb_id, Status: entry_status(entry), Genres: genres,
	}
	if entry.Poster_path != "" {
		item.Poster_url = "/api/v1/posters/" + itoa(entry.Id)
	}
	return item
}

// entry_status reports a title's match state from its files: an entry with any
// matched file is "matched", otherwise it needs a lookup. The catalog no longer
// stores a status column, so the view derives it here.
func entry_status(entry database.Catalog_entry) string {
	if entry.Matched {
		return "matched"
	}
	return "needs_lookup"
}

// episode_status reports an episode's match state from its files, the same way
// entry_status does for a title.
func episode_status(versions []database.Version) string {
	for _, version := range versions {
		if version.Status == "matched" {
			return "matched"
		}
	}
	return "needs_lookup"
}
