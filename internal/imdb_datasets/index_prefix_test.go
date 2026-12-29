package imdb_datasets

import (
	"context"
	"testing"

	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

func synthetic_prefix_index() *Index {
	return New_index([]Title{
		{Id: "tt1000001", Title_type: "movie", Primary_title: "Cobalt et Comete", Original_title: "Cobalt et Comete", Start_year: 1968},
		{Id: "tt1000002", Title_type: "movie", Primary_title: "Cobalt a Comet", Original_title: "Cobalt a Comet", Start_year: 2002},
		{Id: "tt1000003", Title_type: "movie", Primary_title: "Zorblopia", Original_title: "Zorblopia", Start_year: 2016},
		{Id: "tt1000004", Title_type: "movie", Primary_title: "Sequel Name: Extra Chapter", Original_title: "Sequel Name: Extra Chapter", Start_year: 2005},
		{Id: "tt1000005", Title_type: "movie", Primary_title: "Sequel Name", Original_title: "Sequel Name", Start_year: 2028},
		{Id: "tt1000006", Title_type: "movie", Primary_title: "Unrelated Film", Original_title: "Unrelated Film", Start_year: 1968},
		{Id: "tt1000008", Title_type: "movie", Primary_title: "Hidden Story", Original_title: "Hidden Story", Start_year: 2003},
	})
}

func result_ids(results []Result) map[string]bool {
	ids := make(map[string]bool, len(results))
	for _, r := range results {
		ids[r.Id] = true
	}
	return ids
}

func Test_Search_prefix_falls_back_on_localized_title(t *testing.T) {
	index := synthetic_prefix_index()
	got := index.Search("Cobalt a Comet", 1968, scanner.Movie)
	ids := result_ids(got)
	if !ids["tt1000001"] {
		t.Errorf("Search = %+v, want the 1968 title via prefix fallback", got)
	}
	if ids["tt1000006"] {
		t.Errorf("Search = %+v, want unrelated titles excluded", got)
	}
}

func Test_Search_prefix_tolerates_spelling_variant(t *testing.T) {
	index := synthetic_prefix_index()
	got := index.Search("Zorblopolis", 2016, scanner.Movie)
	if ids := result_ids(got); !ids["tt1000003"] {
		t.Errorf("Search = %+v, want the short-prefix match", got)
	}
}

func Test_Search_prefix_triggers_when_exact_year_is_far(t *testing.T) {
	index := synthetic_prefix_index()
	got := index.Search("Sequel Name", 2005, scanner.Movie)
	if ids := result_ids(got); !ids["tt1000004"] {
		t.Errorf("Search = %+v, want the 2005 title alongside the exact 2028 one", got)
	}
}

func Test_offline_match_compact_credit_filename(t *testing.T) {
	index := synthetic_prefix_index()
	m := matcher.New(matcher.Options{Offline: New_matcher_source(index)})
	got := m.Match(context.Background(), matcher.Input{
		File_name: "SeriesName&SecondStar-07 HiddenStory_20031101_CreditXY.avi",
		Kind:      scanner.Movie,
	})
	if !got.Matched || got.Imdb_id != "tt1000008" || got.Year != 2003 {
		t.Errorf("Match = %+v, want the 2003 Hidden Story title", got)
	}
}

func Test_offline_match_short_with_date_stamp(t *testing.T) {
	index := New_index([]Title{
		{Id: "tt1000009", Title_type: "short", Primary_title: "Hidden Story", Start_year: 1952},
	})
	m := matcher.New(matcher.Options{Offline: New_matcher_source(index)})
	got := m.Match(context.Background(), matcher.Input{
		File_name: "HiddenStory_19520524_CreditLT.avi",
		Kind:      scanner.Movie,
	})
	if !got.Matched || got.Imdb_id != "tt1000009" || got.Year != 1952 {
		t.Errorf("Match = %+v, want the 1952 short title", got)
	}
}

func Test_fuzzy_candidates_are_not_auto_accepted_weakly(t *testing.T) {
	index := New_index([]Title{
		{Id: "tt1000010", Title_type: "movie", Primary_title: "Cobalt a Obelix Mise Comet", Start_year: 2002},
	})
	m := matcher.New(matcher.Options{Offline: New_matcher_source(index)})
	got := m.Match(context.Background(), matcher.Input{
		File_name: "Cobalt a Comet.avi",
		Kind:      scanner.Movie,
	})
	if got.Matched {
		t.Errorf("Match = %+v, want a weak fuzzy candidate left for manual review", got)
	}
	if len(got.Candidates) == 0 {
		t.Errorf("Match candidates = %+v, want the fuzzy candidate in the picker", got.Candidates)
	}
}
