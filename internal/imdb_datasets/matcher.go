package imdb_datasets

import (
	"context"

	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

// Matcher_source adapts an Index to the matcher.Offline_source and
// matcher.Progressive_source interfaces so a locally loaded title.basics
// dataset can serve as the offline matching layer.
type Matcher_source struct {
	index *Index
}

// New_matcher_source wraps index for use with the matching pipeline.
func New_matcher_source(index *Index) *Matcher_source {
	return &Matcher_source{index: index}
}

// Search implements matcher.Offline_source by running both exact lookups
// (primary/original titles and akas) and returning their combined candidates.
func (s *Matcher_source) Search(_ context.Context, query string, year int, media_type scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return candidates_from_results(s.index.Search(query, year, media_type)), nil
}

// Search_titles implements the first half of matcher.Progressive_source:
// exact primary/original title matches.
func (s *Matcher_source) Search_titles(ctx context.Context, query string, _ int, media_type scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return candidates_from_results(s.index.Search_titles(ctx, query, media_type)), nil
}

// Search_akas implements the second half of matcher.Progressive_source:
// exact alternative title matches.
func (s *Matcher_source) Search_akas(ctx context.Context, query string, _ int, media_type scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return candidates_from_results(s.index.Search_akas(ctx, query, media_type)), nil
}

// Index returns the underlying index, so debug tooling can run searches
// that go beyond the exact lookups the matcher uses.
func (s *Matcher_source) Index() *Index {
	return s.index
}

func candidates_from_results(results []Result) []matcher.Offline_candidate {
	out := make([]matcher.Offline_candidate, 0, len(results))
	for _, r := range results {
		out = append(out, matcher.Offline_candidate{
			Imdb_id:       r.Id,
			Title:         r.Title,
			Year:          r.Year,
			Media_type:    r.Media_type,
			Genres:        r.Genres,
			Matched_title: r.Matched_title,
			Votes:         r.Votes,
			Rating:        r.Rating,
			Fuzzy:         r.Fuzzy,
		})
	}
	return out
}

// Lookup implements matcher.Offline_resolver so a manual candidate pick can be
// applied purely from the local index, with no TMDB key required.
func (s *Matcher_source) Lookup(_ context.Context, imdb_id string) (*matcher.Result, bool) {
	title, ok := s.index.Lookup(imdb_id)
	if !ok {
		return nil, false
	}
	media_type, ok := media_type_of(title.Title_type)
	if !ok {
		return nil, false
	}
	result := &matcher.Result{
		Matched:         true,
		Confidence:      1,
		Source:          "imdb-datasets",
		Media_type:      media_type,
		Imdb_id:         title.Id,
		Title:           title.Primary_title,
		Original_title:  title.Original_title,
		Year:            title.Start_year,
		Runtime_minutes: title.Runtime_minutes,
		Genres:          split_genres(title.Genres),
	}
	if rating, ok := s.index.Rating(imdb_id); ok {
		result.Rating = rating.Average_rating
		result.Vote_count = rating.Num_votes
	}
	return result, true
}
