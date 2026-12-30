package matcher

import (
	"context"
	"testing"

	"github.com/cybersouris/tomovee/internal/scanner"
)

// Synthetic titles stand in for a classic and its identically named remake:
// both match the localized filename exactly, and only IMDb vote counts tell
// them apart when the filename has no release year.
func Test_match_offline_equal_score_tie_uses_votes(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{
		{Imdb_id: "tt0000100", Title: "Synthetic Tale", Year: 1950,
			Media_type: scanner.Movie, Matched_title: "Synthetic Tale", Votes: 120000},
		{Imdb_id: "tt0000200", Title: "Synthetic Tale", Year: 2020,
			Media_type: scanner.Movie, Matched_title: "Synthetic Tale", Votes: 3000},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Synthetic.Tale.avi", File_name: "Synthetic.Tale.avi", Kind: scanner.Movie,
	})
	if !result.Matched || result.Imdb_id != "tt0000100" {
		t.Fatalf("expected the higher-voted original, got %+v", result)
	}
	if len(result.Candidates) != 2 {
		t.Errorf("candidates = %d, want both versions kept for manual review", len(result.Candidates))
	}
	if result.Candidates[0].Imdb_id != "tt0000100" {
		t.Errorf("first candidate = %q, want the higher-voted original", result.Candidates[0].Imdb_id)
	}
}

func Test_match_offline_equal_score_and_votes_stays_ambiguous(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{
		{Imdb_id: "tt0000100", Title: "Synthetic Tale", Year: 1950,
			Media_type: scanner.Movie, Matched_title: "Synthetic Tale", Votes: 500},
		{Imdb_id: "tt0000200", Title: "Synthetic Tale", Year: 2020,
			Media_type: scanner.Movie, Matched_title: "Synthetic Tale", Votes: 500},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Synthetic.Tale.avi", File_name: "Synthetic.Tale.avi", Kind: scanner.Movie,
	})
	if result.Matched {
		t.Fatalf("equally voted tie must stay for review, got %+v", result)
	}
}

type scripted_offline struct {
	by_query map[string][]Offline_candidate
}

func (f *scripted_offline) Search(_ context.Context, query string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	return f.by_query[query], nil
}

// A noisy first reading can produce weak prefix candidates, while a later
// variant of the same file name hits the exact title. The manual picker must
// still rank the exact candidate above the weak ones.
func Test_match_offline_shortlist_keeps_best_across_hints(t *testing.T) {
	offline := &scripted_offline{by_query: map[string][]Offline_candidate{
		"Synthetic Hero 1": {
			{Imdb_id: "tt0000300", Title: "Synthetic Hobbies", Year: 1990,
				Media_type: scanner.Movie, Matched_title: "Synthetic Hobbies", Fuzzy: true},
		},
		"Synthetic Hero": {
			{Imdb_id: "tt0000400", Title: "Synthetic Hero", Year: 1985,
				Media_type: scanner.Movie, Matched_title: "Synthetic Hero", Votes: 5000},
		},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Synthetic.Hero.1-cz.avi", File_name: "Synthetic.Hero.1-cz.avi",
		Alt_file_name: "Synthetic.Hero.avi", Kind: scanner.Movie,
	})
	if !result.Matched || result.Imdb_id != "tt0000400" {
		t.Fatalf("expected exact candidate from the later hint, got %+v", result)
	}
	if len(result.Candidates) != 2 || result.Candidates[0].Imdb_id != "tt0000400" {
		t.Errorf("candidates = %+v, want the exact candidate first", result.Candidates)
	}
}

// A localized "<franchise> ve filmu <original title>" release name should find
// the original title through one of its exact-key fallback readings.
func Test_match_offline_splits_localized_movie_phrase(t *testing.T) {
	offline := &scripted_offline{by_query: map[string][]Offline_candidate{
		"The Synthetic Hero Movie": {
			{Imdb_id: "tt0000500", Title: "The Synthetic Hero Movie", Year: 2023,
				Media_type: scanner.Movie, Matched_title: "The Synthetic Hero Movie", Votes: 40000},
		},
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path:      "/m/Synthetic Hero ve filmu The Synthetic Hero Movie (2023)(CZ.SK)[720p].mkv",
		File_name: "Synthetic Hero ve filmu The Synthetic Hero Movie (2023)(CZ.SK)[720p].mkv",
		Kind:      scanner.Movie,
	})
	if !result.Matched || result.Imdb_id != "tt0000500" {
		t.Fatalf("expected the original title from the fallback reading, got %+v", result)
	}
}
