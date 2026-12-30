package matcher

import (
	"context"
	"strings"
	"testing"

	"github.com/cybersouris/tomovee/internal/scanner"
)

// recording_offline records every offline query and answers like the
// scripted fake_offline.
type recording_offline struct {
	fake_offline
	queries []string
}

func (f *recording_offline) Search(_ context.Context, query string, _ int, _ scanner.Media_type) ([]Offline_candidate, error) {
	f.queries = append(f.queries, query)
	// The offline index only knows the exact title, so only the cleaned
	// reading yields a candidate.
	if !strings.EqualFold(query, "LADY a Tramp") {
		return nil, f.err
	}
	return f.candidates, f.err
}

func Test_match_offline_tries_title_variants(t *testing.T) {
	offline := &recording_offline{}
	offline.candidates = []Offline_candidate{{
		Imdb_id: "tt0048280", Title: "Lady and the Tramp", Year: 1955,
		Media_type: scanner.Movie, Matched_title: "Lady a Tramp",
	}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/LADY-A-TRAMP-1-cz.avi", File_name: "LADY-A-TRAMP-1-cz.avi", Kind: scanner.Movie,
	})
	if !result.Matched || result.Imdb_id != "tt0048280" {
		t.Fatalf("expected offline match via the cleaned reading, got %+v", result)
	}
	if result.Title != "Lady a Tramp" || result.Year != 1955 {
		t.Errorf("title/year = %q/%d, want the matched aka title", result.Title, result.Year)
	}
	if result.Original_title != "Lady and the Tramp" {
		t.Errorf("original_title = %q, want the primary title", result.Original_title)
	}
	found := false
	for _, q := range offline.queries {
		if strings.EqualFold(q, "LADY a Tramp") {
			found = true
		}
	}
	if !found {
		t.Errorf("offline queries = %v, want the cleaned title", offline.queries)
	}
	if len(result.Candidates) != 1 || result.Candidates[0].Matched_title != "Lady a Tramp" {
		t.Errorf("candidates = %+v, want the matched aka recorded on the candidate", result.Candidates)
	}
}

func Test_match_offline_keeps_title_matched_against_original(t *testing.T) {
	offline := &fake_offline{candidates: []Offline_candidate{{
		Imdb_id: "tt0000600", Title: "Synthetic Original", Year: 1999,
		Media_type: scanner.Movie, Matched_title: "Synthetic Original",
	}}}
	m := New(Options{Offline: offline})

	result := m.Match(context.Background(), Input{
		Path: "/m/Synthetic.Original.1999.mkv", File_name: "Synthetic.Original.1999.mkv", Kind: scanner.Movie,
	})
	if !result.Matched || result.Title != "Synthetic Original" || result.Original_title != "" {
		t.Errorf("original-title match = %+v, want the primary title unchanged", result)
	}
}
