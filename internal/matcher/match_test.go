package matcher

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/cybersouris/tomovee/internal/opensubtitles"
	"github.com/cybersouris/tomovee/internal/scanner"
	"github.com/cybersouris/tomovee/internal/tmdb"
)

// fake_subtitles is a scripted Subtitles_source for tests.
type fake_subtitles struct {
	features []opensubtitles.Feature
	err      error
}

func (f *fake_subtitles) Search_by_hash(_ context.Context, _ string) ([]opensubtitles.Feature, error) {
	return f.features, f.err
}

// fake_offline is a scripted Offline_source for tests. calls counts how often
// the offline layer was consulted, so precedence can be asserted.
type fake_offline struct {
	candidates []Offline_candidate
	err        error
	calls      int
}

func (f *fake_offline) Search(_ context.Context, _ string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	f.calls++
	return f.candidates, f.err
}

// fake_metadata is a scripted Metadata_source for tests.
type fake_metadata struct {
	movies  []tmdb.Movie_search_result
	tv      []tmdb.Tv_search_result
	details map[int]any // *tmdb.Movie_details or *tmdb.Tv_details
	find    *tmdb.Find_result

	search_err error
	detail_err error
	find_err   error
}

func (f *fake_metadata) Search_movie(_ context.Context, _ string, _ int) ([]tmdb.Movie_search_result, error) {
	return f.movies, f.search_err
}

func (f *fake_metadata) Search_tv(_ context.Context, _ string, _ int) ([]tmdb.Tv_search_result, error) {
	return f.tv, f.search_err
}

func (f *fake_metadata) Movie_details(_ context.Context, id int) (*tmdb.Movie_details, error) {
	if f.detail_err != nil {
		return nil, f.detail_err
	}
	if d, ok := f.details[id].(*tmdb.Movie_details); ok {
		return d, nil
	}
	return nil, nil
}

func (f *fake_metadata) Tv_details(_ context.Context, id int) (*tmdb.Tv_details, error) {
	if f.detail_err != nil {
		return nil, f.detail_err
	}
	if d, ok := f.details[id].(*tmdb.Tv_details); ok {
		return d, nil
	}
	return nil, nil
}

func (f *fake_metadata) Find_by_imdb(_ context.Context, _ string) (*tmdb.Find_result, error) {
	return f.find, f.find_err
}

func matrix_movie_details() *tmdb.Movie_details {
	return &tmdb.Movie_details{
		Id:             603,
		Imdb_id:        "tt0133093",
		Title:          "The Matrix",
		Original_title: "The Matrix",
		Release_date:   "1999-03-31",
		Overview:       "A hacker learns the truth.",
		Poster_path:    "/matrix.jpg",
		Vote_average:   8.2,
		Vote_count:     20000,
		Runtime:        136,
		Genres:         []tmdb.Genre{{Id: 28, Name: "Action"}, {Id: 878, Name: "Science Fiction"}},
	}
}

func breaking_bad_tv_details() *tmdb.Tv_details {
	return &tmdb.Tv_details{
		Id:                 1396,
		Imdb_id:            "tt0903747",
		Name:               "Breaking Bad",
		Original_name:      "Breaking Bad",
		First_air_date:     "2008-01-20",
		Overview:           "A chemistry teacher cooks.",
		Poster_path:        "/bb.jpg",
		Vote_average:       9.0,
		Vote_count:         5000,
		Number_of_seasons:  5,
		Number_of_episodes: 62,
		Genres:             []tmdb.Genre{{Id: 18, Name: "Drama"}},
	}
}

func Test_match_by_hash_movie(t *testing.T) {
	subs := &fake_subtitles{features: []opensubtitles.Feature{{
		Title: "The Matrix", Year: 1999, Imdb_id: "tt0133093",
		Tmdb_id: 603, Feature_type: "movie", Download_count: 500,
	}}}
	meta := &fake_metadata{details: map[int]any{603: matrix_movie_details()}}
	m := New(Options{Subtitles: subs, Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv",
		Hash: "8e245d9679d31e12", Kind: scanner.Movie,
	})
	if !result.Matched {
		t.Fatalf("expected a hash match, got %+v", result)
	}
	if result.Source != "opensubtitles" || result.Tmdb_id != 603 || result.Imdb_id != "tt0133093" {
		t.Errorf("identity = %+v", result)
	}
	if result.Title != "The Matrix" || result.Year != 1999 {
		t.Errorf("title/year = %q/%d", result.Title, result.Year)
	}
	if result.Overview == "" || result.Runtime_minutes != 136 || len(result.Genres) != 2 {
		t.Errorf("enrichment missing: %+v", result)
	}
	if result.Confidence != confidence_hash {
		t.Errorf("confidence = %v, want %v", result.Confidence, confidence_hash)
	}
}

func Test_match_by_hash_series_via_imdb(t *testing.T) {
	subs := &fake_subtitles{features: []opensubtitles.Feature{{
		Title: "Breaking Bad", Year: 2008, Imdb_id: "tt0903747",
		Feature_type: "episode", Season: 1, Episode: 1,
	}}}
	find := &tmdb.Find_result{Tv_results: []tmdb.Tv_search_result{{Id: 1396, Name: "Breaking Bad"}}}
	meta := &fake_metadata{details: map[int]any{1396: breaking_bad_tv_details()}, find: find}
	m := New(Options{Subtitles: subs, Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/s/Breaking.Bad.S01E01.mkv", File_name: "Breaking.Bad.S01E01.mkv",
		Hash: "abc123", Kind: scanner.Series,
	})
	if !result.Matched {
		t.Fatalf("expected hash match, got %+v", result)
	}
	if result.Source != "opensubtitles" || result.Tmdb_id != 1396 || result.Imdb_id != "tt0903747" {
		t.Errorf("identity = %+v", result)
	}
	if result.Media_type != scanner.Series || result.Number_of_seasons != 5 || result.Number_of_episodes != 62 {
		t.Errorf("series enrichment = %+v", result)
	}
}

func Test_match_by_hash_error_falls_back_to_search(t *testing.T) {
	subs := &fake_subtitles{err: context.DeadlineExceeded}
	meta := &fake_metadata{
		movies:  []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix", Release_date: "1999-03-31"}},
		details: map[int]any{603: matrix_movie_details()},
	}
	m := New(Options{Subtitles: subs, Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv",
		Hash: "x", Kind: scanner.Movie,
	})
	if !result.Matched || result.Source != "tmdb" {
		t.Fatalf("expected tmdb fallback match, got %+v", result)
	}
	if len(result.Warnings) == 0 {
		t.Fatal("expected a warning about the failed hash lookup")
	}
}

func Test_match_by_search_movie_high_confidence(t *testing.T) {
	meta := &fake_metadata{
		movies:  []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix", Release_date: "1999-03-31"}},
		details: map[int]any{603: matrix_movie_details()},
	}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.BluRay.mkv", File_name: "The.Matrix.1999.BluRay.mkv",
		Kind: scanner.Movie,
	})
	if !result.Matched || result.Tmdb_id != 603 || result.Imdb_id != "tt0133093" {
		t.Fatalf("expected matched movie, got %+v", result)
	}
	if result.Overview == "" || result.Runtime_minutes != 136 {
		t.Errorf("full metadata missing: %+v", result)
	}
	if len(result.Candidates) != 1 {
		t.Errorf("candidates = %d, want 1", len(result.Candidates))
	}
}

func Test_match_by_search_tmdb_folds_diacritics(t *testing.T) {
	meta := &fake_metadata{
		tv: []tmdb.Tv_search_result{{Id: 110514, Name: "Gabinin kouzelný domek", First_air_date: "2021-09-06"}},
		details: map[int]any{110514: &tmdb.Tv_details{
			Id: 110514, Name: "Gabinin kouzelný domek", First_air_date: "2021-09-06",
		}},
	}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/Gabinin kouzelny domek/Season 1/Episode 1.mkv",
		File_name: "Gabinin kouzelny domek", Folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Source != "tmdb" || result.Tmdb_id != 110514 {
		t.Fatalf("expected accentless hint to match accented tmdb title, got %+v", result)
	}
}

func Test_match_by_search_low_confidence(t *testing.T) {
	meta := &fake_metadata{
		movies: []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix", Release_date: "1999-03-31"}},
	}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/m/A.Totally.Different.Film.mkv", File_name: "A.Totally.Different.Film.mkv",
		Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("expected no confident match, got %+v", result)
	}
	if result.Title != "A Totally Different Film" {
		t.Errorf("parsed title = %q", result.Title)
	}
	if len(result.Candidates) == 0 {
		t.Error("expected candidates for manual review")
	}
}

func Test_match_by_search_series(t *testing.T) {
	meta := &fake_metadata{
		tv:      []tmdb.Tv_search_result{{Id: 1396, Name: "Breaking Bad", First_air_date: "2008-01-20"}},
		details: map[int]any{1396: breaking_bad_tv_details()},
	}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/s/Breaking.Bad.S01E01.mkv", File_name: "Breaking.Bad.S01E01.mkv",
		Kind: scanner.Series,
	})
	if !result.Matched || result.Media_type != scanner.Series || result.Tmdb_id != 1396 {
		t.Fatalf("expected series match, got %+v", result)
	}
	if result.Number_of_seasons != 5 || result.Number_of_episodes != 62 {
		t.Errorf("series details = %+v", result)
	}
}

func Test_match_derives_title_from_file_name(t *testing.T) {
	m := New(Options{})
	result := m.Match(context.Background(), Input{
		Path: "/m/No.Year.Movie.mkv", File_name: "No.Year.Movie.mkv", Kind: scanner.Movie,
	})
	if result.Title != "No Year Movie" {
		t.Errorf("title = %q", result.Title)
	}
	if result.Matched {
		t.Error("no sources → must not match")
	}
	found := false
	for _, w := range result.Warnings {
		if w == "no metadata source configured" {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a no-source warning", result.Warnings)
	}
}

func Test_match_with_no_derivable_title(t *testing.T) {
	meta := &fake_metadata{movies: []tmdb.Movie_search_result{{Id: 1, Title: "Whatever"}}}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path: "/m/1080p.mkv", File_name: "1080p.mkv", Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("unexpected match: %+v", result)
	}
	if len(result.Warnings) != 1 || result.Warnings[0] != "could not derive a title from the file name" {
		t.Errorf("warnings = %v", result.Warnings)
	}
}

func Test_match_debug_logs_reasoning(t *testing.T) {
	var buf bytes.Buffer
	debug_logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := New(Options{
		Metadata: &fake_metadata{
			movies: []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix", Release_date: "1999-03-31"}},
			details: map[int]any{
				603: matrix_movie_details(),
			},
		},
		Logger: debug_logger,
	})

	result := m.Match(context.Background(), Input{
		Path: "/m/Matrix.1999.mkv", File_name: "Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched {
		t.Fatalf("expected a match: %+v", result)
	}
	output := buf.String()
	if !strings.Contains(output, "match: start") {
		t.Errorf("debug output missing start log:\n%s", output)
	}
	if !strings.Contains(output, "match: tmdb movie candidate") {
		t.Errorf("debug output missing candidate log:\n%s", output)
	}
	if !strings.Contains(output, "match: search accepted") {
		t.Errorf("debug output missing accepted log:\n%s", output)
	}
	if !strings.Contains(output, "score=") {
		t.Errorf("debug output missing score attribute:\n%s", output)
	}
}

func Test_pick_feature(t *testing.T) {
	movie := opensubtitles.Feature{Feature_type: "movie", Download_count: 10}
	episode := opensubtitles.Feature{Feature_type: "episode", Download_count: 100}
	tvshow := opensubtitles.Feature{Feature_type: "tvshow", Download_count: 50}

	cases := []struct {
		name     string
		features []opensubtitles.Feature
		kind     scanner.Media_type
		want     string
	}{
		{"prefers episode for series", []opensubtitles.Feature{movie, episode}, scanner.Series, "episode"},
		{"prefers download champion", []opensubtitles.Feature{movie, tvshow}, scanner.Series, "tvshow"},
		{"movie when only other feature", []opensubtitles.Feature{movie}, scanner.Series, "movie"},
		{"episode feature for movie kind", []opensubtitles.Feature{episode}, scanner.Movie, "episode"},
	}
	for _, c := range cases {
		got, ok := pick_feature(c.features, c.kind)
		if !ok || got.Feature_type != c.want {
			t.Errorf("pick_feature(%s) = %+v, ok=%v; want %s", c.name, got, ok, c.want)
		}
	}

	if _, ok := pick_feature(nil, scanner.Movie); ok {
		t.Error("expected no match for empty features")
	}
}

func Test_media_type_for_feature(t *testing.T) {
	if got := media_type_for_feature(opensubtitles.Feature{Feature_type: "movie"}); got != scanner.Movie {
		t.Errorf("movie → %v", got)
	}
	for _, ft := range []string{"episode", "tvshow"} {
		if got := media_type_for_feature(opensubtitles.Feature{Feature_type: ft}); got != scanner.Series {
			t.Errorf("%s → %v", ft, got)
		}
	}
	if got := media_type_for_feature(opensubtitles.Feature{Feature_type: "weird"}); got != scanner.Movie {
		t.Errorf("unknown → %v", got)
	}
}

func Test_Offline_source_accessor(t *testing.T) {
	m := New(Options{})
	if got := m.Offline_source(); got != nil {
		t.Fatalf("Offline_source() = %v, want nil before Set_offline", got)
	}
	offline := &fake_offline{}
	m.Set_offline(offline)
	if got := m.Offline_source(); got != offline {
		t.Fatalf("Offline_source() = %v, want the attached source", got)
	}
	m.Set_offline(nil)
	if got := m.Offline_source(); got != nil {
		t.Fatalf("Offline_source() = %v, want nil after Set_offline(nil)", got)
	}
}

func Test_genre_names(t *testing.T) {
	genres := []tmdb.Genre{{Id: 28, Name: "Action"}, {Id: 0, Name: ""}, {Id: 18, Name: "Drama"}}
	got := genre_names(genres)
	if len(got) != 2 || got[0] != "Action" || got[1] != "Drama" {
		t.Errorf("genre_names = %v", got)
	}
}

func Test_top_candidates(t *testing.T) {
	all := make([]Candidate, 10)
	if got := top_candidates(all, max_candidates); len(got) != max_candidates {
		t.Errorf("capped = %d, want %d", len(got), max_candidates)
	}
	short := make([]Candidate, 3)
	if got := top_candidates(short, max_candidates); len(got) != 3 {
		t.Errorf("short = %d, want 3", len(got))
	}
}

func Test_set_offline_activates_layer(t *testing.T) {
	m := New(Options{})
	if m.Has_sources() {
		t.Fatal("matcher without sources reports configured")
	}
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Media_type: scanner.Movie,
	}}}
	m.Set_offline(offline)
	if !m.Has_sources() {
		t.Fatal("matcher does not report sources after Set_offline")
	}
	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Source != "imdb-datasets" || result.Imdb_id != "tt0133093" {
		t.Fatalf("expected offline match after Set_offline, got %+v", result)
	}
	m.Set_offline(nil)
	if m.Has_sources() {
		t.Fatal("matcher still reports sources after Set_offline(nil)")
	}
	result = m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if len(result.Candidates) != 0 {
		t.Errorf("offline consulted after Set_offline(nil): %+v", result.Candidates)
	}
}

func Test_set_sources_swaps_online_layers(t *testing.T) {
	sub := &fake_subtitles{features: []opensubtitles.Feature{{
		Title: "The Matrix", Year: 1999, Imdb_id: "tt0133093",
		Tmdb_id: 603, Feature_type: "movie", Download_count: 500,
	}}}
	meta := &fake_metadata{details: map[int]any{603: matrix_movie_details()}}
	m := New(Options{})

	m.Set_sources(sub, meta)
	if !m.Has_sources() {
		t.Fatal("matcher without sources after Set_sources")
	}
	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
		Hash: "deadbeef",
	})
	if result.Source != "opensubtitles" {
		t.Fatalf("expected hash match via swapped subtitles source, got %+v", result)
	}

	m.Set_sources(nil, nil)
	if m.Has_sources() {
		t.Fatal("matcher still reports sources after Set_sources(nil, nil)")
	}
	result = m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
		Hash: "deadbeef",
	})
	if len(result.Candidates) != 0 {
		t.Errorf("online sources consulted after Set_sources(nil, nil): %+v", result.Candidates)
	}
}

func Test_match_offline_single_candidate(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Media_type: scanner.Movie,
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Source != "imdb-datasets" || result.Imdb_id != "tt0133093" {
		t.Fatalf("expected offline match, got %+v", result)
	}
	if result.Title != "The Matrix" || result.Year != 1999 {
		t.Errorf("title/year = %q/%d", result.Title, result.Year)
	}
}

func Test_match_offline_scores_against_matched_aka(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999,
		Media_type: scanner.Movie, Matched_title: "Matrix",
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Matrix.mkv", File_name: "Matrix.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Imdb_id != "tt0133093" {
		t.Fatalf("expected offline aka match, got %+v", result)
	}
	if result.Confidence != 1 {
		t.Errorf("confidence = %.3f, want 1 for an exact aka match", result.Confidence)
	}
}

func Test_match_offline_carries_genres(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0086759", Title: "Miami Vice", Year: 1984,
		Media_type: scanner.Series, Genres: []string{"Action", "Crime", "Drama"},
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/s/Miami.Vice.S01E01.mkv", File_name: "Miami.Vice.S01E01.mkv", Kind: scanner.Series,
	})
	if !result.Matched || result.Source != "imdb-datasets" || result.Imdb_id != "tt0086759" {
		t.Fatalf("expected offline match, got %+v", result)
	}
	if len(result.Genres) != 3 || result.Genres[0] != "Action" || result.Genres[1] != "Crime" || result.Genres[2] != "Drama" {
		t.Errorf("genres = %v, want [Action Crime Drama]", result.Genres)
	}
}

func Test_match_offline_ambiguous_leaves_for_review(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{
		{Imdb_id: "tt0000005", Title: "Remake", Year: 2000, Media_type: scanner.Movie},
		{Imdb_id: "tt0000006", Title: "Remake", Year: 2000, Media_type: scanner.Movie},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Remake.2000.mkv", File_name: "Remake.2000.mkv", Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("ambiguous offline result must not auto-match: %+v", result)
	}
	if len(result.Candidates) != 2 {
		t.Errorf("candidates = %d, want 2", len(result.Candidates))
	}
}

func Test_match_offline_same_id_different_matched_titles_is_not_ambiguous(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{
		{
			Imdb_id: "tt0000099", Title: "Tajemny Vrch", Year: 2001,
			Media_type: scanner.Movie, Matched_title: "Tajemny Vrch",
		},
		{
			Imdb_id: "tt0000099", Title: "Tajemny Vrch", Year: 2001,
			Media_type: scanner.Movie, Matched_title: "tajemny vrch",
		},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Tajemny.Vrch.2001.mkv", File_name: "Tajemny.Vrch.2001.mkv", Kind: scanner.Movie,
	})
	if !result.Matched {
		t.Fatalf("same-id candidates should not be treated as ambiguous: %+v", result)
	}
	if result.Imdb_id != "tt0000099" {
		t.Fatalf("imdb_id = %q, want tt0000099", result.Imdb_id)
	}
	if len(result.Candidates) != 1 {
		t.Fatalf("candidates = %+v, want 1 deduped candidate", result.Candidates)
	}
}

func Test_match_offline_low_confidence_leaves_for_review(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "Completely Different", Year: 1999, Media_type: scanner.Movie,
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("weak offline result must not auto-match: %+v", result)
	}
	if len(result.Candidates) == 0 {
		t.Error("expected offline candidates for manual review")
	}
}

func Test_match_offline_appends_after_weak_tmdb_search(t *testing.T) {
	meta := &fake_metadata{
		movies: []tmdb.Movie_search_result{{Id: 999, Title: "Unrelated Picture", Release_date: "1980-01-01"}},
	}
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Media_type: scanner.Movie,
	}}}
	m := New(Options{Metadata: meta, Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Source != "imdb-datasets" {
		t.Fatalf("expected offline fallback, got %+v", result)
	}
	if len(result.Candidates) != 2 {
		t.Errorf("candidates = %d, want tmdb + offline", len(result.Candidates))
	}
}

func Test_match_offline_not_consulted_when_tmdb_matches(t *testing.T) {
	meta := &fake_metadata{
		movies:  []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix", Release_date: "1999-03-31"}},
		details: map[int]any{603: matrix_movie_details()},
	}
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Media_type: scanner.Movie,
	}}}
	m := New(Options{Metadata: meta, Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Source != "tmdb" {
		t.Fatalf("expected tmdb match, got %+v", result)
	}
	if offline.calls != 0 {
		t.Errorf("offline consulted %d times after a tmdb match, want 0", offline.calls)
	}
}

func Test_match_offline_error_records_warning(t *testing.T) {
	offline := &fake_offline{err: context.DeadlineExceeded}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/The.Matrix.1999.mkv", File_name: "The.Matrix.1999.mkv", Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("unexpected match: %+v", result)
	}
	if len(result.Warnings) == 0 {
		t.Fatal("expected a warning about the offline lookup")
	}
}

// query_offline answers for each title it was told to recognise, and remembers
// every query it saw.
type query_offline struct {
	answer  map[string]Offline_candidate
	queries []string
}

func (f *query_offline) Search(_ context.Context, query string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	f.queries = append(f.queries, query)
	hit, ok := f.answer[query]
	if !ok {
		return nil, nil
	}
	return []Offline_candidate{hit}, nil
}

func Test_match_tries_alternate_name_when_primary_fails(t *testing.T) {
	offline := &query_offline{answer: map[string]Offline_candidate{
		"Show Extended": {Imdb_id: "tt1000001", Title: "Show Extended", Year: 1999, Media_type: scanner.Series},
	}}
	m := New(Options{Offline: offline})

	// The folder abbreviates the show ("Show"); the entry title spells it out
	// ("Show Extended"). Only the spelled-out reading matches.
	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true,
		Alt_file_name: "Show Extended", Alt_folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Imdb_id != "tt1000001" {
		t.Fatalf("expected the alternate name to match, got %+v (queries %v)", result, offline.queries)
	}
	if len(offline.queries) != 2 || offline.queries[0] != "Show" || offline.queries[1] != "Show Extended" {
		t.Errorf("queries = %v, want [Show \"Show Extended\"]", offline.queries)
	}
}

func Test_match_prefers_primary_name_over_alternate(t *testing.T) {
	// Both readings are plausible and the offline layer answers both; the
	// primary (folder) reading must win and stop the search.
	offline := &query_offline{answer: map[string]Offline_candidate{
		"Show":          {Imdb_id: "tt1000002", Title: "Show", Year: 2001, Media_type: scanner.Series},
		"Show Extended": {Imdb_id: "tt1000006", Title: "Show Extended", Year: 1999, Media_type: scanner.Series},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true,
		Alt_file_name: "Show Extended", Alt_folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Imdb_id != "tt1000002" {
		t.Fatalf("expected the primary name to match, got %+v (queries %v)", result, offline.queries)
	}
	if len(offline.queries) != 1 || offline.queries[0] != "Show" {
		t.Errorf("queries = %v, want only the primary name", offline.queries)
	}
}

func Test_match_alternate_name_merges_candidates(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt1000003", Title: "Totally Unrelated", Year: 1970, Media_type: scanner.Series,
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true,
		Alt_file_name: "Show Extended", Alt_folder_name: true,
		Kind: scanner.Series,
	})
	if result.Matched {
		t.Fatalf("nothing should match: %+v", result)
	}
	if offline.calls != 2 {
		t.Errorf("offline consulted %d times, want once per reading", offline.calls)
	}
	// The one weak candidate is shared by both readings; merging must not
	// duplicate it.
	if len(result.Candidates) != 1 {
		t.Errorf("candidates = %d, want the duplicate dropped to 1", len(result.Candidates))
	}
}

func Test_match_without_alternate_name_queries_once(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt1000004", Title: "Show", Year: 2001, Media_type: scanner.Series,
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true, Kind: scanner.Series,
	})
	if !result.Matched {
		t.Fatalf("expected a match: %+v", result)
	}
	if offline.calls != 1 {
		t.Errorf("offline consulted %d times, want 1 without an alternate name", offline.calls)
	}
}

func Test_match_same_alternate_name_is_ignored(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt1000005", Title: "Show", Year: 2001, Media_type: scanner.Series,
	}}}
	m := New(Options{Offline: offline})

	// An alternate that parses to the primary's title is not a second reading.
	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true,
		Alt_file_name: "Show", Alt_folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched {
		t.Fatalf("expected a match: %+v", result)
	}
	if offline.calls != 1 {
		t.Errorf("offline consulted %d times, want 1 for identical names", offline.calls)
	}
}

// query_metadata records the titles searched and answers only for the ones it
// was told to recognise, so a test can prove which readings were queried.
type query_metadata struct {
	tv      map[string]tmdb.Tv_search_result
	queries []string
}

func (*query_metadata) Search_movie(_ context.Context, _ string, _ int) ([]tmdb.Movie_search_result, error) {
	return nil, nil
}

func (f *query_metadata) Search_tv(_ context.Context, query string, _ int) ([]tmdb.Tv_search_result, error) {
	f.queries = append(f.queries, query)
	if hit, ok := f.tv[query]; ok {
		return []tmdb.Tv_search_result{hit}, nil
	}
	return nil, nil
}

func (*query_metadata) Movie_details(context.Context, int) (*tmdb.Movie_details, error) {
	return nil, nil
}

func (*query_metadata) Tv_details(_ context.Context, id int) (*tmdb.Tv_details, error) {
	return &tmdb.Tv_details{Id: id, Name: "Show Extended", First_air_date: "1999-09-01"}, nil
}

func (*query_metadata) Find_by_imdb(context.Context, string) (*tmdb.Find_result, error) {
	return &tmdb.Find_result{}, nil
}

func Test_match_tries_alternate_name_in_tmdb_search(t *testing.T) {
	meta := &query_metadata{tv: map[string]tmdb.Tv_search_result{
		"Show Extended": {Id: 4242, Name: "Show Extended", First_air_date: "1999-09-01"},
	}}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/Show/Season 1/Episode 1.mkv",
		File_name: "Show", Folder_name: true,
		Alt_file_name: "Show Extended", Alt_folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Source != "tmdb" || result.Tmdb_id != 4242 {
		t.Fatalf("expected the alternate name to match via tmdb, got %+v (queries %v)", result, meta.queries)
	}
	if len(meta.queries) != 2 || meta.queries[0] != "Show" || meta.queries[1] != "Show Extended" {
		t.Errorf("tmdb queries = %v, want [Show \"Show Extended\"]", meta.queries)
	}
}

func Test_match_camel_case_title_via_offline(t *testing.T) {
	offline := &query_offline{answer: map[string]Offline_candidate{
		"Red Dwarf": {Imdb_id: "tt0094535", Title: "Red Dwarf", Year: 1988, Media_type: scanner.Series},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/RedDwarf/Season 1/Episode 1.mkv",
		File_name: "RedDwarf", Folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Imdb_id != "tt0094535" {
		t.Fatalf("expected RedDwarf to match via its split reading, got %+v (queries %v)", result, offline.queries)
	}
	if len(offline.queries) != 2 || offline.queries[0] != "RedDwarf" || offline.queries[1] != "Red Dwarf" {
		t.Errorf("offline queries = %v, want [RedDwarf \"Red Dwarf\"]", offline.queries)
	}
}

func Test_match_camel_case_title_via_tmdb(t *testing.T) {
	meta := &query_metadata{tv: map[string]tmdb.Tv_search_result{
		"Red Dwarf": {Id: 2343, Name: "Red Dwarf", First_air_date: "1988-02-15"},
	}}
	m := New(Options{Metadata: meta})

	result := m.Match(context.Background(), Input{
		Path:      "/tv/RedDwarf/Season 1/Episode 1.mkv",
		File_name: "RedDwarf", Folder_name: true,
		Kind: scanner.Series,
	})
	if !result.Matched || result.Tmdb_id != 2343 {
		t.Fatalf("expected RedDwarf to match via tmdb with its split reading, got %+v (queries %v)", result, meta.queries)
	}
	if len(meta.queries) != 2 || meta.queries[0] != "RedDwarf" || meta.queries[1] != "Red Dwarf" {
		t.Errorf("tmdb queries = %v, want [RedDwarf \"Red Dwarf\"]", meta.queries)
	}
}

func Test_match_strips_season_audio_and_release_group(t *testing.T) {
	offline := &query_offline{answer: map[string]Offline_candidate{
		"Reacher": {Imdb_id: "tt9288030", Title: "Reacher", Year: 2022, Media_type: scanner.Series},
	}}
	m := New(Options{Offline: offline})

	for _, name := range []string{
		"Reacher S03 DDP5 1 x265-HODL",
		"Reacher.S03.DDP5.1.x265-HODL",
		"Reacher.S03.DDP5.1.x265-HODL.mkv",
	} {
		folder := !strings.HasSuffix(name, ".mkv")
		result := m.Match(context.Background(), Input{
			Path:      "/tv/Reacher/" + name,
			File_name: name, Folder_name: folder,
			Kind: scanner.Series,
		})
		if !result.Matched || result.Imdb_id != "tt9288030" {
			t.Errorf("Match(%q) = %+v, want Reacher (tt9288030)", name, result)
		}
		if len(offline.queries) != 1 || offline.queries[0] != "Reacher" {
			t.Errorf("Match(%q) queries = %v, want [Reacher]", name, offline.queries)
		}
		offline.queries = nil
	}
}

// offline_lookup is a scripted Offline_resolver for the manual-match fallback.
type offline_lookup struct {
	fake_offline
	results map[string]Result
}

func (f *offline_lookup) Lookup(_ context.Context, imdb_id string) (*Result, bool) {
	if result, ok := f.results[imdb_id]; ok {
		return &result, true
	}
	return nil, false
}

func Test_resolve_by_imdb_offline(t *testing.T) {
	ctx := context.Background()
	offline := &offline_lookup{results: map[string]Result{
		"tt0133093": {
			Matched: true, Source: "imdb-datasets", Media_type: scanner.Movie,
			Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Rating: 8.2, Vote_count: 24000,
		},
	}}
	m := New(Options{Offline: offline})

	result, ok := m.Resolve_by_imdb_offline(ctx, "tt0133093")
	if !ok {
		t.Fatal("resolve returned false for a known id")
	}
	if !result.Matched || result.Title != "The Matrix" || result.Imdb_id != "tt0133093" {
		t.Fatalf("resolved result = %+v", result)
	}
	if result.Rating != 8.2 {
		t.Errorf("rating = %v, want 8.2", result.Rating)
	}

	if _, ok := m.Resolve_by_imdb_offline(ctx, "tt9999999"); ok {
		t.Error("resolve returned true for an unknown id")
	}
}

func Test_resolve_by_imdb_offline_requires_resolver(t *testing.T) {
	m := New(Options{Offline: &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Media_type: scanner.Movie,
	}}}})
	if _, ok := m.Resolve_by_imdb_offline(context.Background(), "tt0133093"); ok {
		t.Error("resolve must be false when the offline source cannot look up by id")
	}
}

func must_no_err(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// fake_progressive_offline answers the two exact lookups independently, the
// way the local IMDb index does.
type fake_progressive_offline struct {
	fake_offline
	title_hits []Offline_candidate
	aka_hits   []Offline_candidate
	mu         sync.Mutex
	queries    []string
}

func (f *fake_progressive_offline) record(query string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, query)
}

func (f *fake_progressive_offline) Search_titles(_ context.Context, query string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	f.record("titles:" + query)
	return f.title_hits, nil
}

func (f *fake_progressive_offline) Search_akas(_ context.Context, query string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	f.record("akas:" + query)
	return f.aka_hits, nil
}

func Test_has_progressive_search_needs_a_progressive_source(t *testing.T) {
	if New(Options{}).Has_progressive_search() {
		t.Error("matcher without an offline source reports progressive search")
	}
	plain := New(Options{Offline: &fake_offline{}})
	if plain.Has_progressive_search() {
		t.Error("a source that cannot search progressively must not report it")
	}
	if !New(Options{Offline: &fake_progressive_offline{}}).Has_progressive_search() {
		t.Error("a progressive source did not report progressive search")
	}
}

func Test_search_progressive_emits_each_lookup_as_it_arrives(t *testing.T) {
	ctx := context.Background()
	var batches [][]Offline_candidate
	emit := func(cands []Offline_candidate) { batches = append(batches, cands) }

	if err := New(Options{}).Search_progressive(ctx, "matrix", 0, scanner.Movie, emit); err != nil || len(batches) != 0 {
		t.Errorf("without a source = %v, %+v, want nothing", err, batches)
	}
	plain := New(Options{Offline: &fake_offline{}})
	if err := plain.Search_progressive(ctx, "matrix", 0, scanner.Movie, emit); err != nil || len(batches) != 0 {
		t.Errorf("with a plain source = %v, %+v, want nothing", err, batches)
	}

	title := Offline_candidate{Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999, Matched_title: "The Matrix"}
	aka := Offline_candidate{Imdb_id: "tt0234215", Title: "The Matrix Reloaded", Year: 2003, Matched_title: "Matrix"}
	local := &fake_progressive_offline{title_hits: []Offline_candidate{title}, aka_hits: []Offline_candidate{aka}}
	m := New(Options{Offline: local})
	must_no_err(t, m.Search_progressive(ctx, "matrix", 0, scanner.Movie, emit), "progressive search")

	if len(batches) != 2 {
		t.Fatalf("batches = %+v, want one per lookup", batches)
	}
	// Whichever lookup finishes first is emitted first; both must be present.
	found := map[string]bool{}
	for _, batch := range batches {
		if len(batch) != 1 {
			t.Fatalf("batch = %+v, want one candidate", batch)
		}
		found[batch[0].Imdb_id] = true
	}
	if !found["tt0133093"] || !found["tt0234215"] {
		t.Errorf("batches = %+v, want both the title and aka hits", batches)
	}
	if len(local.queries) != 2 {
		t.Fatalf("queries = %v, want both lookups", local.queries)
	}
	queries := map[string]bool{}
	for _, q := range local.queries {
		queries[q] = true
	}
	if !queries["titles:matrix"] || !queries["akas:matrix"] {
		t.Errorf("queries = %v, want both lookups with the user's query", local.queries)
	}
}

func Test_enrich_by_imdb_movie(t *testing.T) {
	meta := &fake_metadata{
		find:    &tmdb.Find_result{Movie_results: []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix"}}},
		details: map[int]any{603: matrix_movie_details()},
	}
	result, err := New(Options{Metadata: meta}).Enrich_by_imdb(context.Background(), scanner.Movie, "tt0133093")
	if err != nil {
		t.Fatalf("enrich: %v", err)
	}
	if !result.Matched || result.Source != "manual" || result.Confidence != 1 {
		t.Errorf("result = %+v", result)
	}
	if result.Title != "The Matrix" || result.Tmdb_id != 603 || result.Media_type != scanner.Movie {
		t.Errorf("identity = %+v", result)
	}
}

func Test_enrich_by_imdb_series(t *testing.T) {
	meta := &fake_metadata{
		find:    &tmdb.Find_result{Tv_results: []tmdb.Tv_search_result{{Id: 1396, Name: "Breaking Bad"}}},
		details: map[int]any{1396: breaking_bad_tv_details()},
	}
	result, err := New(Options{Metadata: meta}).Enrich_by_imdb(context.Background(), scanner.Series, "tt0903747")
	if err != nil {
		t.Fatalf("enrich: %v", err)
	}
	if result.Title != "Breaking Bad" || result.Media_type != scanner.Series {
		t.Errorf("result = %+v", result)
	}
	if result.Number_of_seasons != 5 || result.Number_of_episodes != 62 {
		t.Errorf("series data = %+v", result)
	}
}

// A series asked for by IMDb id, where TMDB only knows the movie of the same id,
// still resolves as a movie rather than reporting nothing.
func Test_enrich_by_imdb_series_falls_back_to_the_movie(t *testing.T) {
	meta := &fake_metadata{
		find:    &tmdb.Find_result{Movie_results: []tmdb.Movie_search_result{{Id: 603, Title: "The Matrix"}}},
		details: map[int]any{603: matrix_movie_details()},
	}
	result, err := New(Options{Metadata: meta}).Enrich_by_imdb(context.Background(), scanner.Series, "tt0133093")
	if err != nil {
		t.Fatalf("enrich: %v", err)
	}
	if result.Title != "The Matrix" || result.Media_type != scanner.Movie {
		t.Errorf("result = %+v", result)
	}
}

func Test_enrich_by_imdb_without_a_tmdb_match(t *testing.T) {
	m := New(Options{Metadata: &fake_metadata{find: &tmdb.Find_result{}}})
	if _, err := m.Enrich_by_imdb(context.Background(), scanner.Movie, "tt9999999"); err == nil {
		t.Fatal("expected an error for an id TMDB does not know")
	}
}

func Test_enrich_by_imdb_reports_lookup_failures(t *testing.T) {
	m := New(Options{Metadata: &fake_metadata{find_err: context.Canceled}})
	if _, err := m.Enrich_by_imdb(context.Background(), scanner.Movie, "tt0133093"); err == nil {
		t.Fatal("expected the lookup error to surface")
	}
}
