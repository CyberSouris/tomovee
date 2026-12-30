package imdb_datasets

import (
	"compress/gzip"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

const test_tsv = `tconst	titleType	primaryTitle	originalTitle	isAdult	startYear	endYear	runtimeMinutes	genres
tt0133093	movie	The Matrix	The Matrix	0	1999	\N	136	Action,Sci-Fi
tt0234215	movie	The Matrix Reloaded	The Matrix Reloaded	0	2003	\N	138	Action,Sci-Fi
tt0903747	tvSeries	Breaking Bad	Breaking Bad	0	2008	2013	49	Crime,Drama
tt0111161	movie	The Shawshank Redemption	The Shawshank Redemption	0	1994	\N	142	Drama
tt0000001	short	Some Short	Some Short	0	1900	\N	1	Short
tt0000002	videoGame	Some Game	Some Game	0	2001	\N	0	Action
tt0000003	movie	Amélie	Le Fabuleux Destin d'Amélie Poulain	0	2001	\N	122	Comedy,Romance
tt0000005	movie	Remake	Remake	0	2000	\N	90	Drama
tt0000006	movie	Remake	Remake	0	2000	\N	95	Drama
`

func Test_parse_titles(t *testing.T) {
	titles, err := Parse_titles(strings.NewReader(test_tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(titles) != 9 {
		t.Fatalf("titles = %d, want 9", len(titles))
	}
	first := titles[0]
	if first.Id != "tt0133093" || first.Title_type != "movie" {
		t.Errorf("first = %+v", first)
	}
	if first.Primary_title != "The Matrix" || first.Start_year != 1999 || first.Runtime_minutes != 136 {
		t.Errorf("first = %+v", first)
	}
	if first.End_year != 0 {
		t.Errorf("null endYear = %d, want 0", first.End_year)
	}
	if first.Genres != "Action,Sci-Fi" {
		t.Errorf("genres = %q", first.Genres)
	}
}

func Test_parse_titles_column_order_independent(t *testing.T) {
	reordered := "startYear\ttconst\ttitleType\tprimaryTitle\toriginalTitle\tisAdult\tendYear\truntimeMinutes\tgenres\n" +
		"1999\ttt0133093\tmovie\tThe Matrix\tThe Matrix\t0\t\\N\t136\tAction\n"
	titles, err := Parse_titles(strings.NewReader(reordered))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(titles) != 1 || titles[0].Start_year != 1999 || titles[0].Id != "tt0133093" {
		t.Fatalf("titles = %+v", titles)
	}
}

func Test_parse_titles_missing_column(t *testing.T) {
	if _, err := Parse_titles(strings.NewReader("tconst\ttitleType\n")); err == nil {
		t.Fatal("expected error for malformed header")
	}
}

func Test_parse_akas(t *testing.T) {
	tsv := `titleId	ordering	title	region	language	types	attributes	isOriginalTitle
tt0133093	1	The Matrix	US	en	original		1
tt0133093	2	Matrix	NA	\N	title	in Latin alphabet	0
tt0133093	3	マトリックス	JP	ja	\N	\N	0
tt0903747	1	Breaking Bad	US	en	original		0
`
	akas, err := Parse_akas(strings.NewReader(tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(akas) != 4 {
		t.Fatalf("akas = %d, want 4", len(akas))
	}
	if akas[1].Title != "Matrix" || !akas[0].Is_original {
		t.Errorf("akas[0] = %+v, akas[1] = %+v", akas[0], akas[1])
	}
}

func Test_parse_akas_with_quoted_titles(t *testing.T) {
	tsv := "titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n" +
		"tt9000001\t1\t\"Synthetic Title\" and More\tXX\txx\timdbDisplay\t\\N\t0\n" +
		"tt9000001\t2\tLocalized Synthetic Name\tCZ\tcs\timdbDisplay\t\\N\t0\n" +
		"tt9000001\t3\tAnother Name\tSK\tsk\timdbDisplay\t\\N\t0\n"
	akas, err := Parse_akas(strings.NewReader(tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(akas) != 3 {
		t.Fatalf("akas = %d, want 3; rows after a quote were swallowed", len(akas))
	}
	if akas[0].Title != "\"Synthetic Title\" and More" || akas[1].Title != "Localized Synthetic Name" {
		t.Errorf("akas = %+v, want literal quotes and intact following rows", akas)
	}
	if akas[1].Region != "CZ" || akas[2].Region != "SK" {
		t.Errorf("regions shifted: %+v", akas)
	}
}

func Test_parse_episodes(t *testing.T) {
	tsv := `tconst	parentTconst	seasonNumber	episodeNumber
tt1586952	tt0903747	1	1
tt1586954	tt0903747	1	2
tt3322312	tt0903747	1	99
`
	episodes, err := Parse_episodes(strings.NewReader(tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(episodes) != 3 || episodes[0].Parent_id != "tt0903747" || episodes[0].Season != 1 {
		t.Fatalf("episodes = %+v", episodes)
	}
}

func Test_parse_ratings(t *testing.T) {
	tsv := `tconst	averageRating	numVotes
tt0133093	8.7	2500000
tt0903747	9.5	2300000
`
	ratings, err := Parse_ratings(strings.NewReader(tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ratings) != 2 {
		t.Fatalf("ratings = %d, want 2", len(ratings))
	}
	if ratings[0].Average_rating != 8.7 || ratings[0].Num_votes != 2500000 {
		t.Errorf("ratings[0] = %+v", ratings[0])
	}
}

func Test_index_episodes_ratings(t *testing.T) {
	index := must_index(t)
	episodes, err := Parse_episodes(strings.NewReader(
		"tconst\tparentTconst\tseasonNumber\tepisodeNumber\n" +
			"tt1586952\ttt0903747\t1\t1\n" +
			"tt0000007\ttt0903747\t0\t1\n"))
	if err != nil {
		t.Fatalf("parse episodes: %v", err)
	}
	index.Index_episodes(episodes)

	episode, ok := index.Episode_lookup("tt0903747", 1, 1)
	if !ok || episode.Id != "tt1586952" {
		t.Errorf("episode lookup = %+v, ok=%v", episode, ok)
	}
	if _, ok := index.Episode_lookup("tt0903747", 2, 1); ok {
		t.Error("unexpected episode hit")
	}
	all := index.Episodes("tt0903747")
	if len(all) != 2 {
		t.Fatalf("episodes = %+v, want 2", all)
	}
	if !all[1].Is_special {
		t.Errorf("season 0 row should be marked special: %+v", all[1])
	}

	ratings, err := Parse_ratings(strings.NewReader("tconst\taverageRating\tnumVotes\ntt0133093\t8.7\t2500000\n"))
	if err != nil {
		t.Fatalf("parse ratings: %v", err)
	}
	index.Index_ratings(ratings)
	got := index.Search("The Matrix", 0, scanner.Movie)
	if len(got) != 1 || got[0].Rating != 8.7 || got[0].Votes != 2500000 {
		t.Errorf("search with rating = %+v", got)
	}
}

func Test_search_by_akas(t *testing.T) {
	index := must_index(t)
	akas, err := Parse_akas(strings.NewReader(
		"titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n" +
			"tt0133093\t1\tMatrix\tNA\t\\N\ttitle\t\t0\n" +
			"tt0133093\t2\tThe Matrix\tUS\ten\toriginal\t\t1\n"))
	if err != nil {
		t.Fatalf("parse akas: %v", err)
	}
	index.Index_akas(akas)

	got := index.Search("Matrix", 0, scanner.Movie)
	if len(got) != 1 || got[0].Id != "tt0133093" {
		t.Fatalf("aka search = %+v, want single matrix entry", got)
	}
	if got[0].Matched_title != "Matrix" {
		t.Errorf("matched_title = %q, want the original aka spelling", got[0].Matched_title)
	}
	if titles := index.Search_titles(context.Background(), "Matrix", scanner.Movie); len(titles) != 0 {
		t.Errorf("primary/original lookup found an aka hit: %+v", titles)
	}
	if akas := index.Search_akas(context.Background(), "Matrix", scanner.Movie); len(akas) != 1 || akas[0].Matched_title != "Matrix" {
		t.Errorf("aka lookup = %+v, want the Matrix aka", akas)
	}
}

func accented_aka_index(t *testing.T) *Index {
	t.Helper()
	index := New_index([]Title{{
		Id: "tt9165438", Title_type: "tvSeries",
		Primary_title: "Gabby's Dollhouse", Original_title: "Gabby's Dollhouse",
		Start_year: 2021,
	}})
	akas, err := Parse_akas(strings.NewReader(
		"titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n" +
			"tt9165438\t1\tGabinin kouzelný domek\tCZ\tcs\timdbDisplay\t\t0\n"))
	must_no_err(t, err, "parse akas")
	index.Index_akas(akas)
	return index
}

func Test_search_akas_matches_accentless_query(t *testing.T) {
	index := accented_aka_index(t)

	got := index.Search("Gabinin kouzelny domek", 0, scanner.Series)
	if len(got) != 1 || got[0].Id != "tt9165438" {
		t.Fatalf("accentless aka search = %+v, want Gabby's Dollhouse", got)
	}
	if got[0].Matched_title != "Gabinin kouzelný domek" {
		t.Errorf("matched_title = %q, want the original aka spelling", got[0].Matched_title)
	}
	assert_accentless_aka_scores_exactly(t, New_matcher_source(index))
}

func assert_accentless_aka_scores_exactly(t *testing.T, source matcher.Offline_source) {
	t.Helper()
	result := matcher.New(matcher.Options{Offline: source}).Match(context.Background(), matcher.Input{
		Path: "/s/Gabinin kouzelny domek (2021).mkv", File_name: "Gabinin kouzelny domek (2021).mkv", Kind: scanner.Series,
	})
	if !result.Matched || result.Confidence != 1 || result.Title != "Gabinin kouzelný domek" {
		t.Errorf("accentless aka match = %+v, want exact match titled after the aka", result)
	}
	if result.Original_title != "Gabby's Dollhouse" {
		t.Errorf("original_title = %q, want the primary title Gabby's Dollhouse", result.Original_title)
	}
}

func Test_search_akas_deduplicates_folded_variants(t *testing.T) {
	index := New_index([]Title{{
		Id: "tt0133093", Title_type: "movie",
		Primary_title: "The Matrix", Original_title: "The Matrix",
		Start_year: 1999,
	}})
	index.Index_akas([]Akas{
		{Id: "tt0133093", Title: "La Matrice"},
		{Id: "tt0133093", Title: "La Matrice!"},
	})
	got := index.Search("La Matrice", 0, scanner.Movie)
	if len(got) != 1 || got[0].Matched_title != "La Matrice" {
		t.Errorf("aka search = %+v, want one result with the original spelling", got)
	}
}

func Test_open_directory_loads_optional_datasets(t *testing.T) {
	dir := t.TempDir()
	write_gz := func(name string, data string) {
		t.Helper()
		path := filepath.Join(dir, name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		gz := gzip.NewWriter(file)
		if _, err := gz.Write([]byte(data)); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("gz close: %v", err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}
	write_gz("title.basics.tsv.gz", test_tsv)
	write_gz("title.akas.tsv.gz",
		"titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n"+
			"tt0133093\t1\tMatrix\tNA\t\\N\ttitle\t\tfalse\n")
	write_gz("title.episode.tsv.gz",
		"tconst\tparentTconst\tseasonNumber\tepisodeNumber\n"+
			"tt1586952\ttt0903747\t1\t1\n")

	index, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open directory: %v", err)
	}
	if index.Count() != 8 {
		t.Errorf("count = %d, want 8", index.Count())
	}
	if got := index.Search("Matrix", 0, scanner.Movie); len(got) != 1 || got[0].Id != "tt0133093" {
		t.Errorf("aka search = %+v", got)
	}
	if got := index.Search("The Matrix", 0, scanner.Movie); len(got) != 1 {
		t.Errorf("primary search = %+v", got)
	}
}

func Test_open_gzip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "title.basics.tsv.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	gz := gzip.NewWriter(file)
	if _, err := gz.Write([]byte(test_tsv)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gz close: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	index, err := Open(path, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if index.Count() != 8 {
		t.Errorf("count = %d, want 8 catalogued titles (videoGame excluded)", index.Count())
	}
	if got := index.Search("The Matrix", 1999, scanner.Movie); len(got) != 1 || got[0].Id != "tt0133093" {
		t.Errorf("search = %+v", got)
	}
}

func Test_exact_lookups_report_the_matched_title(t *testing.T) {
	index := must_index(t)
	ctx := context.Background()
	titles := index.Search_titles(ctx, "The Matrix", scanner.Movie)
	if len(titles) != 1 || titles[0].Matched_title != "The Matrix" {
		t.Fatalf("primary title lookup = %+v", titles)
	}
	originals := index.Search_titles(ctx, "Le Fabuleux Destin d'Amélie Poulain", scanner.Movie)
	if len(originals) != 1 || originals[0].Matched_title != "Le Fabuleux Destin d'Amélie Poulain" {
		t.Fatalf("original title lookup = %+v", originals)
	}
	if got := index.Search_akas(ctx, "The Matrix", scanner.Movie); len(got) != 0 {
		t.Errorf("aka lookup on a primary title = %+v, want nothing", got)
	}
}

func Test_exact_lookups_filter_by_media_type(t *testing.T) {
	index := must_index(t)
	ctx := context.Background()
	if got := index.Search_titles(ctx, "Breaking Bad", scanner.Movie); len(got) != 0 {
		t.Errorf("movie title lookup found a series: %+v", got)
	}
	got := index.Search_titles(ctx, "Breaking Bad", scanner.Series)
	if len(got) != 1 || got[0].Id != "tt0903747" || got[0].Media_type != scanner.Series {
		t.Fatalf("series title lookup = %+v", got)
	}
}

func Test_exact_lookups_without_an_index_or_query(t *testing.T) {
	ctx := context.Background()
	empty := New_index(nil)
	if got := empty.Search_titles(ctx, "matrix", scanner.Movie); got != nil {
		t.Errorf("title lookup on an empty index = %+v, want nothing", got)
	}
	if got := empty.Search_akas(ctx, "matrix", scanner.Movie); got != nil {
		t.Errorf("aka lookup on an empty index = %+v, want nothing", got)
	}
	if got := must_index(t).Search_titles(ctx, "  !? ", scanner.Movie); got != nil {
		t.Errorf("punctuation-only query = %+v, want nothing", got)
	}
}

func Test_search_progressive_source_serves_both_lookups(t *testing.T) {
	source := New_matcher_source(must_index(t))
	ctx := context.Background()
	got, err := source.Search_titles(ctx, "The Matrix", 0, scanner.Movie)
	must_no_err(t, err, "title lookup")
	if len(got) != 1 || got[0].Imdb_id != "tt0133093" {
		t.Fatalf("title candidates = %+v, want The Matrix", got)
	}
	if got[0].Imdb_id == "" || got[0].Media_type != scanner.Movie || got[0].Matched_title == "" {
		t.Errorf("candidate = %+v", got[0])
	}
	if len(got[0].Genres) == 0 {
		t.Errorf("genres were dropped: %+v", got[0])
	}
	akas, err := source.Search_akas(ctx, "matrix", 0, scanner.Movie)
	must_no_err(t, err, "aka lookup")
	if len(akas) != 0 {
		t.Errorf("aka candidates = %+v, want nothing without akas indexed", akas)
	}
}

func Test_search_normalizes_query(t *testing.T) {
	index := must_index(t)
	for _, query := range []string{"The Matrix", "the.matrix", "The  Matrix!", "THE-MATRIX"} {
		got := index.Search(query, 0, scanner.Movie)
		if len(got) == 0 {
			t.Errorf("Search(%q) returned nothing", query)
		}
	}
}

func Test_search_by_original_title(t *testing.T) {
	index := must_index(t)
	got := index.Search("Le Fabuleux Destin d'Amélie Poulain", 0, scanner.Movie)
	if len(got) != 1 || got[0].Id != "tt0000003" {
		t.Fatalf("search = %+v", got)
	}
	if got[0].Title != "Amélie" {
		t.Errorf("primary title = %q, want Amélie", got[0].Title)
	}
}

func Test_search_filters_by_media_type(t *testing.T) {
	index := must_index(t)
	if got := index.Search("Breaking Bad", 0, scanner.Movie); len(got) != 0 {
		t.Errorf("movie search found a series: %+v", got)
	}
	got := index.Search("Breaking Bad", 0, scanner.Series)
	if len(got) != 1 || got[0].Id != "tt0903747" || got[0].Media_type != scanner.Series {
		t.Fatalf("series search = %+v", got)
	}
	if got[0].End_year != 2013 {
		t.Errorf("end year = %d, want 2013", got[0].End_year)
	}
}

func Test_search_unknown_or_stripped_types(t *testing.T) {
	index := must_index(t)
	if got := index.Search("Some Short", 0, scanner.Movie); len(got) != 1 || got[0].Id != "tt0000001" {
		t.Errorf("short should be catalogued as a movie: %+v", got)
	}
	if got := index.Search("Some Game", 0, scanner.Movie); len(got) != 0 {
		t.Errorf("videoGame should not be catalogued: %+v", got)
	}
}

func Test_search_ambiguous_returns_all(t *testing.T) {
	index := must_index(t)
	got := index.Search("Remake", 0, scanner.Movie)
	if len(got) != 2 {
		t.Fatalf("ambiguous search = %+v, want 2", got)
	}
}

func Test_search_empty(t *testing.T) {
	index := must_index(t)
	if got := index.Search("   ", 0, scanner.Movie); got != nil {
		t.Errorf("blank query = %+v", got)
	}
	if got := index.Search("Nonexistent Film", 0, scanner.Movie); len(got) != 0 {
		t.Errorf("unknown query = %+v", got)
	}
}

func Test_open_reuses_and_rebuilds_index(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "title.basics.tsv"), []byte(test_tsv), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	index, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if index.Count() != 8 {
		t.Fatalf("count = %d, want 8", index.Count())
	}
	if err := index.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	index, err = Open(dir, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := index.Search("The Matrix", 0, scanner.Movie); len(got) != 1 || got[0].Id != "tt0133093" {
		t.Errorf("search after reopen = %+v", got)
	}
	_ = index.Close()

	// A dataset newer than the index triggers a rebuild.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, "title.basics.tsv"), now.Add(time.Minute), now.Add(time.Minute)); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	index, err = Open(dir, nil)
	if err != nil {
		t.Fatalf("reopen after touch: %v", err)
	}
	defer index.Close()
	if index.Count() != 8 {
		t.Errorf("count after rebuild = %d, want 8", index.Count())
	}
}

func Test_open_single_file_builds_sidecar_index(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "title.basics.tsv")
	if err := os.WriteFile(path, []byte(test_tsv), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	index, err := Open(path, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer index.Close()
	if index.Count() != 8 {
		t.Errorf("count = %d, want 8", index.Count())
	}
	if _, err := os.Stat(filepath.Join(dir, Index_db_name)); err != nil {
		t.Errorf("sidecar index not created: %v", err)
	}
}

func assert_build_events(t *testing.T, events []Build_progress) {
	t.Helper()
	var got_stale, got_import, got_ready, got_basics_done bool
	for _, p := range events {
		switch p.Step {
		case Build_stale:
			got_stale = true
		case Build_import:
			if p.Dataset == "title.basics" {
				got_import = true
				if p.Done && p.Rows != 9 {
					t.Errorf("basics done rows = %d, want 9", p.Rows)
				}
			}
			if p.Dataset == "title.basics" && p.Done {
				got_basics_done = true
			}
		case Build_ready:
			got_ready = true
		}
	}
	if !got_stale || !got_import || !got_basics_done || !got_ready {
		t.Errorf("events = %+v, want stale/import/ready with basics done", events)
	}
}

func Test_open_with_progress_reports_build_stages(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "title.basics.tsv"), []byte(test_tsv), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	var events []Build_progress
	index, err := Open_with_progress(dir, nil, func(p Build_progress) {
		events = append(events, p)
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	assert_build_events(t, events)

	_ = index.Close()

	var reuse *Build_progress
	index, err = Open_with_progress(dir, nil, func(p Build_progress) {
		if p.Step == Build_reuse {
			reuse = &p
		}
	})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer index.Close()
	if reuse == nil {
		t.Error("expected a reuse event when reopening a fresh index")
	}
}

func Test_open_with_progress_context_cancelled(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "title.basics.tsv"), []byte(test_tsv), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	index, err := Open_with_progress_context(ctx, dir, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if index != nil {
		_ = index.Close()
		t.Error("cancelled open returned an index")
	}
}

// A directory with no exports and no reusable index beside it cannot be
// indexed, so the open has to report the export error instead of returning an
// empty index.
func Test_open_without_datasets_reports_an_error(t *testing.T) {
	index, err := Open(t.TempDir(), nil)
	if index != nil {
		_ = index.Close()
		t.Fatal("open returned an index for a directory without exports")
	}
	if err == nil || !strings.Contains(err.Error(), "does not look like IMDb export data") {
		t.Fatalf("err = %v, want the export-data error", err)
	}
	if strings.Count(err.Error(), "imdb_datasets:") != 1 {
		t.Errorf("err = %v, want no duplicated package/context prefix", err)
	}
}

// A streamed index directory holds only tomovee_imdb.db, no exports. When that
// database predates the current schema it cannot be used, and the error must
// say the index is outdated rather than blaming missing export files.
func Test_open_outdated_index_without_exports_reports_outdated(t *testing.T) {
	cases := []struct {
		version int
		want    string
	}{
		{0, "predates schema versioning"},
		{schema_version - 1, "outdated"},
		{schema_version + 1, "newer version"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		db, err := open_file_db(filepath.Join(dir, Index_db_name))
		must_no_err(t, err, "open index db")
		must_no_err(t, create_schema(db), "create schema")
		_, err = db.Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, c.version)
		must_no_err(t, err, "set schema version")
		must_no_err(t, db.Close(), "close index db")

		index, err := Open(dir, nil)
		if index != nil {
			_ = index.Close()
			t.Fatalf("version %d: open returned an index", c.version)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("version %d: err = %v, want %q", c.version, err, c.want)
		}
		if strings.Contains(err.Error(), "does not look like IMDb export data") {
			t.Errorf("version %d: err = %v, should not blame missing export data", c.version, err)
		}
	}
}

// An export that resolves but cannot be parsed fails after dataset_files has
// accepted it; that build failure has to reach the caller rather than leave a
// half-built index behind.
func Test_open_reports_a_failed_build(t *testing.T) {
	dir := t.TempDir()
	// A header missing the required tconst column makes the import fail.
	bad := "titleType\tprimaryTitle\n" + "movie\tThe Matrix\n"
	if err := os.WriteFile(filepath.Join(dir, "title.basics.tsv"), []byte(bad), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	index, err := Open(dir, nil)
	if index != nil {
		_ = index.Close()
		t.Fatal("open returned an index for an unparseable export")
	}
	if err == nil || !strings.Contains(err.Error(), "missing column") {
		t.Fatalf("err = %v, want the missing-column build error", err)
	}
	if _, stat_err := os.Stat(filepath.Join(dir, Index_db_name)); !os.IsNotExist(stat_err) {
		t.Errorf("failed build left an index behind: %v", stat_err)
	}
}

func Test_lookup(t *testing.T) {
	index := must_index(t)
	title, ok := index.Lookup("tt0133093")
	if !ok || title.Primary_title != "The Matrix" {
		t.Fatalf("lookup = %+v, ok=%v", title, ok)
	}
	if _, ok := index.Lookup("tt9999999"); ok {
		t.Error("unexpected lookup hit")
	}
}

func Test_normalize_title(t *testing.T) {
	cases := map[string]string{
		"The Matrix":               "the matrix",
		"The.Matrix":               "the matrix",
		"À Bientôt":                "a bientot",
		"Gabinin kouzelný domek":   "gabinin kouzelny domek",
		"Blade Runner 2049 (2017)": "blade runner 2049 2017",
	}
	for in, want := range cases {
		if got := Normalize_title(in); got != want {
			t.Errorf("Normalize_title(%q) = %q, want %q", in, got, want)
		}
	}
}

func Test_matcher_source_adapter(t *testing.T) {
	source := New_matcher_source(must_index(t))
	got, err := source.Search(context.TODO(), "The Matrix", 1999, scanner.Movie)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(got) != 1 || got[0].Imdb_id != "tt0133093" || got[0].Title != "The Matrix" {
		t.Fatalf("candidates = %+v", got)
	}
}

func Test_matcher_source_offline_lookup(t *testing.T) {
	index := must_index(t)
	if _, ok := index.Lookup("tt0133093"); !ok {
		t.Fatal("fixture missing tt0133093")
	}
	ratings, err := Parse_ratings(strings.NewReader("tconst\taverageRating\tnumVotes\ntt0133093\t8.7\t2500000\n"))
	if err != nil {
		t.Fatalf("parse ratings: %v", err)
	}
	index.Index_ratings(ratings)

	source := New_matcher_source(index)
	result, ok := source.Lookup(context.TODO(), "tt0133093")
	if !ok {
		t.Fatal("lookup reported not found for known id")
	}
	if !result.Matched || result.Source != "imdb-datasets" || result.Media_type != scanner.Movie {
		t.Fatalf("result = %+v", result)
	}
	if result.Title != "The Matrix" || result.Year != 1999 {
		t.Errorf("title/year = %q/%d", result.Title, result.Year)
	}
	if result.Rating != 8.7 || result.Vote_count != 2500000 {
		t.Errorf("rating/votes = %v/%d", result.Rating, result.Vote_count)
	}

	if _, ok := source.Lookup(context.TODO(), "tt9999999"); ok {
		t.Error("lookup reported found for unknown id")
	}
}

func must_no_err(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func must_index(t *testing.T) *Index {
	t.Helper()
	titles, err := Parse_titles(strings.NewReader(test_tsv))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return New_index(titles)
}

// The file-based build reads title.ratings through its own streaming path, so
// the ratings table has to fill the same way the in-memory indexer fills it.
func Test_import_dataset_streams_ratings_into_the_index(t *testing.T) {
	index := must_index(t)
	err := import_dataset(index.db, "title.ratings", strings.NewReader(
		"tconst\taverageRating\tnumVotes\n"+
			"tt0133093\t8.7\t2500000\n"+
			"tt0903747\t9.5\t2300000\n"),
		slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("import ratings: %v", err)
	}
	var count int
	if err := index.db.QueryRow("SELECT COUNT(*) FROM title_rating").Scan(&count); err != nil {
		t.Fatalf("count ratings: %v", err)
	}
	if count != 2 {
		t.Fatalf("ratings = %d, want 2", count)
	}
	got := index.Search("Breaking Bad", 0, scanner.Series)
	if len(got) != 1 || got[0].Rating != 9.5 || got[0].Votes != 2300000 {
		t.Errorf("search after import = %+v", got)
	}
	if err := import_dataset(index.db, "title.nope", strings.NewReader(""), slog.New(slog.DiscardHandler), nil); err == nil {
		t.Error("an unknown dataset should be an error")
	}
}
