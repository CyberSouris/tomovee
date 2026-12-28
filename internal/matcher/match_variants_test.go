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
	if result.Title != "Lady and the Tramp" || result.Year != 1955 {
		t.Errorf("title/year = %q/%d", result.Title, result.Year)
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
}
