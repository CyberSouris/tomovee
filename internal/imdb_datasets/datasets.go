// Package imdb_datasets consumes the offline IMDb dataset exports
// (https://datasets.imdbws.com/) for local, network-free enrichment and
// verification of titles, years, and IMDb ids. It is the third source in the
// matching pipeline, used to fill gaps when online services are down or keys
// are missing.
package imdb_datasets

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybersouris/tomovee/internal/scanner"
)

// Title is one record of the IMDb title.basics.tsv dataset.
type Title struct {
	Id              string // tconst, e.g. "tt0133093"
	Title_type      string // movie, tvSeries, tvMovie, ...
	Primary_title   string
	Original_title  string
	Adult           bool
	Start_year      int
	End_year        int
	Runtime_minutes int
	Genres          string // comma-separated, may be empty
}

// Akas is one record of the IMDb title.akas.tsv dataset: an alternative title
// (localized, transliterated, or original) for a title.
type Akas struct {
	Id          string // tconst
	Ordering    int
	Title       string
	Region      string
	Language    string
	Types       string
	Attributes  string
	Is_original bool
}

// Episode is one record of the IMDb title.episode.tsv dataset, linking an
// episode title to its parent series.
type Episode struct {
	Id        string // tconst of the episode title
	Parent_id string // tconst of the series
	Season    int
	Episode   int
}

// Rating is one record of the IMDb title.ratings.tsv dataset.
type Rating struct {
	Id             string // tconst
	Average_rating float64
	Num_votes      int
}

// Parse_titles reads headline title.basics.tsv data (column order
// independent, tab-separated, "\N" for null) from r. Malformed rows are
// skipped rather than aborting the load.
func Parse_titles(r io.Reader) ([]Title, error) {
	reader, column, err := make_tsv_reader(r, "title.basics",
		[]string{"tconst", "titleType", "primaryTitle", "originalTitle", "isAdult", "startYear", "endYear", "runtimeMinutes", "genres"})
	if err != nil {
		return nil, err
	}
	get := column_getter(column)

	var titles []Title
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("imdb_datasets: parse row: %w", err)
		}
		titles = append(titles, Title{
			Id:              get(rec, "tconst"),
			Title_type:      get(rec, "titleType"),
			Primary_title:   get(rec, "primaryTitle"),
			Original_title:  get(rec, "originalTitle"),
			Adult:           parse_bool(get(rec, "isAdult")),
			Start_year:      parse_int(get(rec, "startYear")),
			End_year:        parse_int(get(rec, "endYear")),
			Runtime_minutes: parse_int(get(rec, "runtimeMinutes")),
			Genres:          clean_null(get(rec, "genres")),
		})
	}
	return titles, nil
}

// Parse_akas reads title.akas.tsv data from r.
func Parse_akas(r io.Reader) ([]Akas, error) {
	reader, column, err := make_tsv_reader(r, "title.akas",
		[]string{"titleId", "ordering", "title", "region", "language", "types", "attributes", "isOriginalTitle"})
	if err != nil {
		return nil, err
	}
	get := column_getter(column)

	var akas []Akas
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("imdb_datasets: parse row: %w", err)
		}
		akas = append(akas, Akas{
			Id:          get(rec, "titleId"),
			Ordering:    parse_int(get(rec, "ordering")),
			Title:       clean_null(get(rec, "title")),
			Region:      clean_null(get(rec, "region")),
			Language:    clean_null(get(rec, "language")),
			Types:       clean_null(get(rec, "types")),
			Attributes:  clean_null(get(rec, "attributes")),
			Is_original: parse_bool(get(rec, "isOriginalTitle")),
		})
	}
	return akas, nil
}

// Parse_episodes reads title.episode.tsv data from r.
func Parse_episodes(r io.Reader) ([]Episode, error) {
	reader, column, err := make_tsv_reader(r, "title.episode",
		[]string{"tconst", "parentTconst", "seasonNumber", "episodeNumber"})
	if err != nil {
		return nil, err
	}
	get := column_getter(column)

	var episodes []Episode
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("imdb_datasets: parse row: %w", err)
		}
		episodes = append(episodes, Episode{
			Id:        get(rec, "tconst"),
			Parent_id: get(rec, "parentTconst"),
			Season:    parse_int(get(rec, "seasonNumber")),
			Episode:   parse_int(get(rec, "episodeNumber")),
		})
	}
	return episodes, nil
}

// Parse_ratings reads title.ratings.tsv data from r.
func Parse_ratings(r io.Reader) ([]Rating, error) {
	reader, column, err := make_tsv_reader(r, "title.ratings",
		[]string{"tconst", "averageRating", "numVotes"})
	if err != nil {
		return nil, err
	}
	get := column_getter(column)

	var ratings []Rating
	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("imdb_datasets: parse row: %w", err)
		}
		ratings = append(ratings, Rating{
			Id:             get(rec, "tconst"),
			Average_rating: parse_float(get(rec, "averageRating")),
			Num_votes:      parse_int(get(rec, "numVotes")),
		})
	}
	return ratings, nil
}

// tsv_reader reads IMDb's tab-separated exports one line at a time. IMDb TSVs
// have no CSV quoting: quotes inside a title (e.g. `"Some Title" and More`) are
// literal characters, and `\N` denotes null. encoding/csv with LazyQuotes
// treats a leading quote as an opening quoted field and then swallows every
// following line until it finds a closing quote, corrupting one row and losing
// all the alternative titles in between.
type tsv_reader struct {
	scanner *bufio.Scanner
	columns int
}

// tsv_parse_error marks a single malformed line that each_row can skip without
// aborting an import.
type tsv_parse_error struct {
	err error
}

func (e *tsv_parse_error) Error() string { return e.err.Error() }
func (e *tsv_parse_error) Unwrap() error { return e.err }

// make_tsv_reader validates a TSV dataset header and returns the reader plus
// its column index.
func make_tsv_reader(r io.Reader, name string, required []string) (*tsv_reader, map[string]int, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	reader := &tsv_reader{scanner: scanner}

	header, err := reader.raw_line()
	if err != nil {
		if err == io.EOF {
			return reader, nil, nil
		}
		return nil, nil, fmt.Errorf("imdb_datasets: read header: %w", err)
	}
	reader.columns = len(header)
	column := make(map[string]int, len(header))
	for i, title := range header {
		column[title] = i
	}
	for _, title := range required {
		if _, ok := column[title]; !ok {
			return nil, nil, fmt.Errorf("imdb_datasets: missing column %q in %s", title, name)
		}
	}
	return reader, column, nil
}

func (r *tsv_reader) raw_line() ([]string, error) {
	if !r.scanner.Scan() {
		if err := r.scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	return strings.Split(r.scanner.Text(), "\t"), nil
}

// Read returns the tab-separated fields of the next line, never interpreting
// quotes as field delimiters.
func (r *tsv_reader) Read() ([]string, error) {
	rec, err := r.raw_line()
	if err != nil {
		return nil, err
	}
	if len(rec) < r.columns {
		return nil, &tsv_parse_error{err: fmt.Errorf("imdb_datasets: expected %d columns, got %d", r.columns, len(rec))}
	}
	return rec, nil
}

func column_getter(column map[string]int) func([]string, string) string {
	return func(rec []string, name string) string {
		if i, ok := column[name]; ok && i < len(rec) {
			return rec[i]
		}
		return ""
	}
}

// Open makes the IMDb datasets at path queryable. path is either a directory
// holding the export files (title.basics.tsv(.gz) plus the optional
// title.akas/episode/ratings files) or a single title.basics file; when a
// single file is given, sibling dataset files in the same directory are still
// picked up if present.
//
// The exports are parsed once into an indexed SQLite database written next to
// them, then queried lazily; opening an already built index does not hold the
// datasets in memory. Rebuilding happens automatically when an export is
// newer than the index.
func Open(path string, logs *slog.Logger) (*Index, error) {
	return Open_with_progress(path, logs, nil)
}

// Open_with_progress is Open, additionally reporting index build events
// (importing datasets, rows processed) through on_progress. on_progress may be
// nil to keep the plain behaviour. Because building a fresh index can take a
// long time, callers that must serve immediately should run this in the
// background and report it to the user.
// Open_with_progress is Open, additionally reporting index build events (importing
// datasets, rows processed) through on_progress. on_progress may be nil. It uses
// context.Background() and is therefore not cancellable; see
// Open_with_progress_context for a cancellable variant.
func Open_with_progress(path string, logs *slog.Logger, on_progress func(Build_progress)) (*Index, error) {
	return Open_with_progress_context(context.Background(), path, logs, on_progress)
}

// Open_with_progress_context is Open_with_progress with a caller-supplied
// context, so an in-flight build can be cancelled. A cancelled build returns
// ctx.Err() (and the resulting index, if any, should be discarded).
func Open_with_progress_context(ctx context.Context, path string, logs *slog.Logger, on_progress func(Build_progress)) (*Index, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("imdb_datasets: stat %s: %w", path, err)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	dir := path
	if !info.IsDir() {
		dir = filepath.Dir(path)
	}
	db_path := filepath.Join(dir, Index_db_name)
	if err := ensure_index_db(path, db_path, logs, on_progress); err != nil {
		return nil, err
	}
	db, err := open_file_db(db_path)
	if err != nil {
		return nil, fmt.Errorf("imdb_datasets: open index: %w", err)
	}
	return &Index{db: db}, nil
}

// ensure_index_db makes sure db_path holds an index for path: an up-to-date
// one is reused as-is (Build_reuse), a stale one is rebuilt (Build_stale
// through Build_ready), and when the exports are unavailable the existing
// index is either reused or reported as outdated instead of blaming the
// missing exports.
func ensure_index_db(path, db_path string, logs *slog.Logger, on_progress func(Build_progress)) error {
	if index_db_fresh(path, db_path) {
		report_progress(on_progress, Build_progress{Step: Build_reuse})
		return nil
	}
	files, err := dataset_files(path)
	if err == nil {
		if on_progress != nil {
			on_progress(Build_progress{Step: Build_stale, Total: dataset_total_bytes(files)})
		}
		if err := build_index_db(path, db_path, logs, on_progress); err != nil {
			return err
		}
		report_progress(on_progress, Build_progress{Step: Build_ready})
		return nil
	}
	if info, stat_err := os.Stat(db_path); stat_err == nil && !info.IsDir() {
		switch version := index_db_version(db_path); {
		case version == schema_version:
			report_progress(on_progress, Build_progress{Step: Build_reuse})
			return nil
		case version == 0:
			return fmt.Errorf("imdb_datasets: index %s is unreadable or predates schema versioning; re-import the IMDb datasets from Settings", db_path)
		case version < schema_version:
			return fmt.Errorf("imdb_datasets: index %s is outdated (schema version %d, need %d); re-import the IMDb datasets from Settings", db_path, version, schema_version)
		default:
			return fmt.Errorf("imdb_datasets: index %s was built by a newer version (schema version %d, expected %d); update Tomovee", db_path, version, schema_version)
		}
	}
	return err
}

// dataset_total_bytes sums the source file sizes, so Build_stale can report
// how many bytes the rebuild will read.
func dataset_total_bytes(files map[string]string) int64 {
	var total int64
	for file := range files {
		if stat, err := os.Stat(file); err == nil {
			total += stat.Size()
		}
	}
	return total
}

// report_progress sends p to on_progress when the caller asked for progress;
// a nil callback keeps the plain behaviour.
func report_progress(on_progress func(Build_progress), p Build_progress) {
	if on_progress != nil {
		on_progress(p)
	}
}

// byte_counter records the number of bytes read from the wrapped reader, used
// to report byte-based build progress against the source file size.
type byte_counter struct {
	r io.Reader
	n int64
}

func (c *byte_counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func read_file(path string, counter *byte_counter) (io.ReadCloser, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	counter.r = file
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(counter)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("decompress %s: %w", path, err)
		}
		return gzip_reader{gz, file}, nil
	}
	return file, nil
}

// gzip_reader closes the underlying file when the gzip stream reaches EOF or
// is closed.
type gzip_reader struct {
	gz   *gzip.Reader
	file *os.File
}

func (r gzip_reader) Read(p []byte) (int, error) { return r.gz.Read(p) }
func (r gzip_reader) Close() error {
	_ = r.gz.Close()
	return r.file.Close()
}

// media_type_of maps an IMDb titleType to the catalog media type. Movies are
// "movie"/"tvMovie"/"tvSpecial"/"short" (theatrical shorts in a media library
// are catalogued as movies); series are "tvSeries"/"tvMiniSeries".
// Unknown types (video, videoGame, ...) are not catalogued.
func media_type_of(title_type string) (scanner.Media_type, bool) {
	switch title_type {
	case "movie", "tvMovie", "tvSpecial", "short":
		return scanner.Movie, true
	case "tvSeries", "tvMiniSeries":
		return scanner.Series, true
	}
	return 0, false
}

func parse_int(value string) int {
	value = clean_null(value)
	if value == "" {
		return 0
	}
	n := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func parse_float(value string) float64 {
	value = clean_null(value)
	if value == "" {
		return 0
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0
	}
	return n
}

func parse_bool(value string) bool {
	return clean_null(value) == "1"
}

func clean_null(value string) string {
	if value == `\N` {
		return ""
	}
	return value
}
