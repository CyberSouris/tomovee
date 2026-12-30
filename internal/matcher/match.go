package matcher

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync/atomic"

	"github.com/cybersouris/tomovee/internal/opensubtitles"
	"github.com/cybersouris/tomovee/internal/scanner"
	"github.com/cybersouris/tomovee/internal/tmdb"
)

const (
	// confidence_hash is assigned to content-hash matches, which are highly
	// reliable.
	confidence_hash = 0.95
	// default_min_confidence is the threshold a search result must reach to be
	// accepted without manual review.
	default_min_confidence = 0.6
	// fuzzy_min_confidence is the stricter threshold for candidates found by
	// prefix/approximate offline lookup rather than an exact title key.
	fuzzy_min_confidence = 0.8
	// max_candidates is how many alternatives are surfaced for manual matching.
	max_candidates = 5
)

// Subtitles_source looks up features by OpenSubtitles file hash.
type Subtitles_source interface {
	Search_by_hash(ctx context.Context, hash string) ([]opensubtitles.Feature, error)
}

// Metadata_source provides TMDB search and detail lookups.
type Metadata_source interface {
	Search_movie(ctx context.Context, query string, year int) ([]tmdb.Movie_search_result, error)
	Search_tv(ctx context.Context, query string, year int) ([]tmdb.Tv_search_result, error)
	Movie_details(ctx context.Context, id int) (*tmdb.Movie_details, error)
	Tv_details(ctx context.Context, id int) (*tmdb.Tv_details, error)
	Find_by_imdb(ctx context.Context, imdb_id string) (*tmdb.Find_result, error)
}

// Offline_source supplies candidate matches from a local dataset (IMDb
// datasets) when online services are unreachable or inconclusive. It is the
// third layer of the matching pipeline.
type Offline_source interface {
	Search(ctx context.Context, query string, year int, media_type scanner.Media_type) ([]Offline_candidate, error)
}

// Progressive_source extends Offline_source for sources that can answer their
// two exact lookups independently: primary/original titles and alternative
// titles. Manual matching streams each lookup's candidates as soon as it
// completes, without waiting for the other.
type Progressive_source interface {
	Search_titles(ctx context.Context, query string, year int, media_type scanner.Media_type) ([]Offline_candidate, error)
	Search_akas(ctx context.Context, query string, year int, media_type scanner.Media_type) ([]Offline_candidate, error)
}

// Offline_resolver is the optional capability of an Offline_source to resolve
// one exact IMDb id into a complete result, letting a manual candidate pick be
// applied purely from the local index when no TMDB API key is configured.
type Offline_resolver interface {
	Lookup(ctx context.Context, imdb_id string) (*Result, bool)
}

// Has_progressive_search reports whether the attached offline source supports
// streaming the two exact lookups separately.
func (m *Matcher) Has_progressive_search() bool {
	ref := m.offline.Load()
	if ref == nil {
		return false
	}
	_, ok := ref.src.(Progressive_source)
	return ok
}

// Search_progressive runs the primary/original-title and aka lookups in
// parallel and calls emit once per lookup with its candidates as soon as that
// lookup finishes. Cancelling ctx aborts the lookup that is still running.
func (m *Matcher) Search_progressive(ctx context.Context, query string, year int, media_type scanner.Media_type, emit func([]Offline_candidate)) error {
	ref := m.offline.Load()
	if ref == nil {
		return nil
	}
	src, ok := ref.src.(Progressive_source)
	if !ok {
		return nil
	}
	run_ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type batch struct {
		candidates []Offline_candidate
		err        error
	}
	lookups := []func(context.Context, string, int, scanner.Media_type) ([]Offline_candidate, error){
		src.Search_titles, src.Search_akas,
	}
	results := make(chan batch, len(lookups))
	for _, lookup := range lookups {
		go func(fn func(context.Context, string, int, scanner.Media_type) ([]Offline_candidate, error)) {
			c, err := fn(run_ctx, query, year, media_type)
			results <- batch{c, err}
		}(lookup)
	}
	for range lookups {
		select {
		case <-run_ctx.Done():
			return run_ctx.Err()
		case b := <-results:
			if b.err != nil {
				return b.err
			}
			emit(b.candidates)
		}
	}
	return nil
}

// Offline_candidate is one local-dataset match. Matched_title is the primary,
// original, or alternative title that matched the query, used for scoring.
type Offline_candidate struct {
	Imdb_id       string
	Title         string
	Year          int
	Media_type    scanner.Media_type
	Genres        []string
	Matched_title string
	Votes         int
	Rating        float64
	// Fuzzy marks a candidate found by approximate lookup rather than an exact
	// title key, so automatic acceptance can require more confidence.
	Fuzzy bool
}

// Input describes a single file to identify.
type Input struct {
	Path string
	// File_name is the file (or folder) name whose title drives the lookup.
	File_name string
	// Folder_name marks File_name as a folder name: it is parsed without the
	// extension stripping normally applied to media file names, so dotted show
	// folders ("The.Office") resolve to the right title.
	Folder_name bool
	// Alt_file_name is a second, equally plausible name for the same file,
	// tried when File_name does not match confidently. A show folder and the
	// title the catalog recorded for it can disagree (an abbreviation versus
	// the full name), and either reading may be the real one. Empty (or
	// parsing to the same title) disables the second lookup.
	Alt_file_name string
	// Alt_folder_name marks Alt_file_name as a folder name, like Folder_name.
	Alt_folder_name bool
	// Alt2_file_name is a third reading (e.g. the episode file name itself when
	// the folder is misspelled).
	Alt2_file_name string
	// Alt2_folder_name marks Alt2_file_name as a folder name.
	Alt2_folder_name bool
	Hash             string
	Kind             scanner.Media_type
}

// Candidate is one possible match, kept for manual review.
type Candidate struct {
	Source        string
	Tmdb_id       int
	Imdb_id       string
	Title         string
	Matched_title string // spelling that actually matched: the AKA or the primary/original title
	Year          int
	Score         float64
	Votes         int
	Overview      string
	Poster_path   string
	Genres        []string
}

// Result is the outcome of matching a single file.
type Result struct {
	Matched            bool
	Confidence         float64
	Source             string
	Media_type         scanner.Media_type
	Tmdb_id            int
	Imdb_id            string
	Title              string
	Original_title     string
	Year               int
	Overview           string
	Rating             float64
	Vote_count         int
	Genres             []string
	Runtime_minutes    int
	Poster_path        string
	Number_of_seasons  int
	Number_of_episodes int
	First_air_date     string
	Last_air_date      string
	Candidates         []Candidate
	Warnings           []string
}

// Options configures a Matcher.
type Options struct {
	Subtitles      Subtitles_source
	Metadata       Metadata_source
	Offline        Offline_source
	Min_confidence float64
	Logger         *slog.Logger
}

// offline_ref boxes an Offline_source so it can be swapped atomically without
// races against matching jobs already running.
type offline_ref struct {
	src Offline_source
}

// sources_ref boxes the online Sources so they can be swapped atomically
// without races against matching jobs already running.
type sources_ref struct {
	subtitles Subtitles_source
	metadata  Metadata_source
}

// Matcher runs the matching pipeline: OpenSubtitles hash first, then a TMDB
// title search, then the offline IMDb dataset, leaving unmatched files for
// manual review.
type Matcher struct {
	sources        atomic.Pointer[sources_ref]
	offline        atomic.Pointer[offline_ref]
	min_confidence float64
	logger         *slog.Logger
}

// New builds a Matcher from opts.
func New(opts Options) *Matcher {
	min_confidence := opts.Min_confidence
	if min_confidence <= 0 {
		min_confidence = default_min_confidence
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	m := &Matcher{
		min_confidence: min_confidence,
		logger:         logger,
	}
	m.Set_sources(opts.Subtitles, opts.Metadata)
	m.Set_offline(opts.Offline)
	return m
}

// source returns the currently configured online sources (OpenSubtitles and
// TMDB). It is safe to call while matching jobs are running; a nil value means
// that layer is disabled.
func (m *Matcher) source() (Subtitles_source, Metadata_source) {
	ref := m.sources.Load()
	if ref == nil {
		return nil, nil
	}
	return ref.subtitles, ref.metadata
}

// Set_sources attaches or replaces the online matching sources (OpenSubtitles
// and TMDB). It is safe to call while matching jobs are running, letting
// credentials saved from the web UI take effect without restarting the server.
func (m *Matcher) Set_sources(subtitles Subtitles_source, metadata Metadata_source) {
	if subtitles == nil && metadata == nil {
		m.sources.Store(nil)
		return
	}
	m.sources.Store(&sources_ref{subtitles: subtitles, metadata: metadata})
}

// Set_offline attaches or replaces the offline dataset source used as the
// final matching layer. A nil source disables the offline layer. It is safe to
// call while matching jobs are running, letting a dataset that finished
// loading in the background activate without restarting the pipeline.
func (m *Matcher) Set_offline(src Offline_source) {
	if src == nil {
		m.offline.Store(nil)
		return
	}
	m.offline.Store(&offline_ref{src: src})
}

// Offline_source returns the currently attached offline dataset source, or
// nil when none is attached. Other components (for example the web debug API
// for searching the local IMDb dataset) use it to run the same lookups the
// matching pipeline runs, without going through the matcher.
func (m *Matcher) Offline_source() Offline_source {
	ref := m.offline.Load()
	if ref == nil {
		return nil
	}
	return ref.src
}

// Has_sources reports whether at least one metadata source is configured, so
// callers can refuse to start a background job that could never match anything.
func (m *Matcher) Has_sources() bool {
	sub, meta := m.source()
	return meta != nil || sub != nil || m.offline.Load() != nil
}

// Match identifies a file, always returning a result. A result with
// Matched == false carries the parsed title/year and any candidates for manual
// matching. When Input carries an Alt_file_name it is read as a second,
// equally plausible name for the same file: the hash is tried once, then each
// reading drives a search of its own, and a confident match under either name
// wins.
func (m *Matcher) Match(ctx context.Context, input Input) *Result {
	sub, meta := m.source()
	hints := input_hints(input)
	hint := hints[0]
	m.logger.Debug("match: start",
		"file", input.File_name, "kind", input.Kind,
		"title", hint.Title, "year", hint.Year,
		"hash_lookup", sub != nil, "search", meta != nil)
	result := &Result{Media_type: input.Kind, Title: hint.Title, Year: hint.Year}

	if input.Hash != "" && sub != nil {
		hash_result, err := m.match_by_hash(ctx, input, hint)
		if err != nil {
			result.Warnings = append(result.Warnings, "opensubtitles hash lookup: "+err.Error())
			m.logger.Debug("match: hash lookup failed", "file", input.File_name, "error", err)
		} else if hash_result != nil {
			m.logger.Debug("match: hash matched", "file", input.File_name,
				"source", hash_result.Source, "title", hash_result.Title,
				"year", hash_result.Year, "tmdb_id", hash_result.Tmdb_id,
				"imdb_id", hash_result.Imdb_id, "confidence", hash_result.Confidence)
			return hash_result
		} else {
			m.logger.Debug("match: no hash feature", "file", input.File_name)
		}
	}

	// Try each reading of the name in turn. A match under the first name ends
	// the search; otherwise every reading contributes candidates, so an
	// ambiguous file still offers the user every plausible title.
	for _, h := range hints {
		if meta != nil {
			search_result := m.match_by_search(ctx, input, h)
			search_result.Candidates = merge_candidates(result.Candidates, search_result.Candidates)
			search_result.Warnings = append(search_result.Warnings, result.Warnings...)
			if search_result.Matched {
				m.logger.Debug("match: search matched", "file", input.File_name,
					"source", search_result.Source, "title", search_result.Title,
					"year", search_result.Year, "tmdb_id", search_result.Tmdb_id,
					"confidence", search_result.Confidence)
				return search_result
			}
			result = search_result
		}
		if ref := m.offline.Load(); ref != nil {
			m.match_offline(ctx, input, h, result, ref.src)
			if result.Matched {
				m.logger.Debug("match: offline matched", "file", input.File_name,
					"source", result.Source, "title", result.Title,
					"year", result.Year, "imdb_id", result.Imdb_id,
					"confidence", result.Confidence)
				return result
			}
		}
	}
	if !result.Matched && len(result.Warnings) == 0 && meta == nil && m.offline.Load() == nil {
		result.Warnings = append(result.Warnings, "no metadata source configured")
	}
	if !result.Matched {
		m.logger.Debug("match: no match",
			"file", input.File_name, "candidates", len(result.Candidates),
			"warnings", result.Warnings)
	}
	return result
}

// input_hints parses the one or more names an Input carries into the filename
// hints the search layers use, in priority order. Alternate names are
// dropped when they are empty or parse to the same title as an earlier
// reading, so duplicates cost nothing.
func input_hints(input Input) []Filename_hint {
	names := []struct {
		name   string
		folder bool
	}{
		{name: input.File_name, folder: input.Folder_name},
	}
	if input.Alt_file_name != "" {
		names = append(names, struct {
			name   string
			folder bool
		}{name: input.Alt_file_name, folder: input.Alt_folder_name})
	}
	if input.Alt2_file_name != "" {
		names = append(names, struct {
			name   string
			folder bool
		}{name: input.Alt2_file_name, folder: input.Alt2_folder_name})
	}

	hints := make([]Filename_hint, 0, len(names))
	for _, n := range names {
		if n.name == "" {
			continue
		}
		alt := parse_input_name(n.name, n.folder)
		if alt.Title == "" {
			continue
		}
		// A purely numeric title ("01", "1 900") with no year is an
		// episode or collection number, not a title, so it must not be
		// looked up as one.
		if is_numeric_title(alt.Title) && alt.Year == 0 {
			continue
		}
		dup := false
		for _, existing := range hints {
			if existing.Title == alt.Title {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		hints = append(hints, alt)
	}
	if len(hints) == 0 {
		hints = []Filename_hint{{}}
	}
	expanded := make([]Filename_hint, 0, len(hints)*4)
	for _, h := range hints {
		expanded = append(expanded, h)
		// A compact CamelCase name ("RedDwarf") misses the exact-key lookup
		// of the offline IMDb index and can also miss a TMDB search, so try
		// a space-separated reading as a fallback for every name.
		if split := split_camel_case(h.Title); split != h.Title && !has_hint_title(expanded, split) {
			variant := h
			variant.Title = split
			expanded = append(expanded, variant)
		}
		// Release decoration in the name ("LADY-A-TRAMP-1-cz",
		// "Asterix 1 - Asterix a Galové") can hide the real title, so try
		// the progressively cleaned readings too.
		for _, v := range title_lookup_variants(h.Title) {
			if has_hint_title(expanded, v) {
				continue
			}
			variant := h
			variant.Title = v
			expanded = append(expanded, variant)
		}
	}
	return expanded
}

func has_hint_title(hints []Filename_hint, title string) bool {
	for _, h := range hints {
		if h.Title == title {
			return true
		}
	}
	return false
}

// parse_input_name parses one name of an Input, honouring the folder flag.
func parse_input_name(name string, folder bool) Filename_hint {
	if folder {
		return Parse_foldername(name)
	}
	return Parse_filename(name)
}

func (m *Matcher) match_by_hash(ctx context.Context, input Input, hint Filename_hint) (*Result, error) {
	sub, meta := m.source()
	features, err := sub.Search_by_hash(ctx, input.Hash)
	if err != nil {
		return nil, err
	}
	feature, ok := pick_feature(features, input.Kind)
	if !ok {
		return nil, nil
	}

	result := &Result{
		Matched:    true,
		Confidence: confidence_hash,
		Source:     "opensubtitles",
		Media_type: media_type_for_feature(feature),
		Tmdb_id:    feature.Tmdb_id,
		Imdb_id:    feature.Imdb_id,
		Title:      feature.Title,
		Year:       feature.Year,
	}
	if result.Title == "" {
		result.Title = hint.Title
	}
	if result.Year == 0 {
		result.Year = hint.Year
	}

	if meta != nil {
		if err := m.enrich(ctx, result); err != nil {
			result.Warnings = append(result.Warnings, "tmdb enrichment: "+err.Error())
		}
	}
	return result, nil
}

func (m *Matcher) match_by_search(ctx context.Context, input Input, hint Filename_hint) *Result {
	result := &Result{Media_type: input.Kind, Title: hint.Title, Year: hint.Year}
	if hint.Title == "" {
		result.Warnings = append(result.Warnings, "could not derive a title from the file name")
		return result
	}

	if input.Kind == scanner.Series {
		return m.search_series(ctx, hint, result)
	}
	return m.search_movie(ctx, hint, result)
}

func (m *Matcher) search_movie(ctx context.Context, hint Filename_hint, result *Result) *Result {
	_, meta := m.source()
	results, err := meta.Search_movie(ctx, hint.Title, hint.Year)
	if err != nil {
		result.Warnings = append(result.Warnings, "tmdb movie search: "+err.Error())
		m.logger.Debug("match: tmdb movie search failed",
			"title", hint.Title, "year", hint.Year, "error", err)
		return result
	}
	m.logger.Debug("match: tmdb movie search results",
		"title", hint.Title, "year", hint.Year, "count", len(results))
	scored := make([]Candidate, 0, len(results))
	for _, r := range results {
		year := tmdb.Year_from_date(r.Release_date)
		score := score_match(hint.Title, hint.Year, r.Title, year)
		m.logger.Debug("match: tmdb movie candidate",
			"id", r.Id, "title", r.Title, "year", year, "score", score)
		scored = append(scored, Candidate{
			Source:      "tmdb",
			Tmdb_id:     r.Id,
			Title:       r.Title,
			Year:        year,
			Score:       score,
			Overview:    r.Overview,
			Poster_path: r.Poster_path,
		})
	}
	return m.finish_search(ctx, result, scored, hint)
}

func (m *Matcher) search_series(ctx context.Context, hint Filename_hint, result *Result) *Result {
	_, meta := m.source()
	results, err := meta.Search_tv(ctx, hint.Title, hint.Year)
	if err != nil {
		result.Warnings = append(result.Warnings, "tmdb tv search: "+err.Error())
		m.logger.Debug("match: tmdb tv search failed",
			"title", hint.Title, "year", hint.Year, "error", err)
		return result
	}
	m.logger.Debug("match: tmdb tv search results",
		"title", hint.Title, "year", hint.Year, "count", len(results))
	scored := make([]Candidate, 0, len(results))
	for _, r := range results {
		year := tmdb.Year_from_date(r.First_air_date)
		score := score_match(hint.Title, hint.Year, r.Name, year)
		m.logger.Debug("match: tmdb tv candidate",
			"id", r.Id, "title", r.Name, "year", year, "score", score)
		scored = append(scored, Candidate{
			Source:      "tmdb",
			Tmdb_id:     r.Id,
			Title:       r.Name,
			Year:        year,
			Score:       score,
			Overview:    r.Overview,
			Poster_path: r.Poster_path,
		})
	}
	return m.finish_search(ctx, result, scored, hint)
}

// finish_search sorts candidates, accepts the best if confident enough, and
// otherwise records the candidates for manual matching.
func (m *Matcher) finish_search(ctx context.Context, result *Result, scored []Candidate, hint Filename_hint) *Result {
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	result.Candidates = top_candidates(scored, max_candidates)
	if len(scored) == 0 || scored[0].Score < m.min_confidence {
		best := float64(0)
		if len(scored) > 0 {
			best = scored[0].Score
		}
		m.logger.Debug("match: search below threshold",
			"title", hint.Title, "best_score", best, "min_confidence", m.min_confidence)
		return result
	}

	best := scored[0]
	m.logger.Debug("match: search accepted", "title", best.Title, "year", best.Year,
		"score", best.Score, "tmdb_id", best.Tmdb_id)
	result.Matched = true
	result.Confidence = best.Score
	result.Source = "tmdb"
	result.Tmdb_id = best.Tmdb_id

	var err error
	if result.Media_type == scanner.Series {
		err = m.fill_from_tv_id(ctx, result, best.Tmdb_id)
	} else {
		err = m.fill_from_movie_id(ctx, result, best.Tmdb_id)
	}
	if err != nil {
		result.Warnings = append(result.Warnings, "tmdb details: "+err.Error())
	}
	_ = hint
	return result
}

// match_offline queries the offline dataset for candidates. It never discards
// a TMDB match; when TMDB was inconclusive it appends offline candidates and
// auto-accepts an unambiguous, confident one.
func (m *Matcher) match_offline(ctx context.Context, input Input, hint Filename_hint, result *Result, offline Offline_source) {
	if hint.Title == "" {
		return
	}
	candidates, err := offline.Search(ctx, hint.Title, hint.Year, input.Kind)
	if err != nil {
		result.Warnings = append(result.Warnings, "imdb datasets lookup: "+err.Error())
		m.logger.Debug("match: imdb datasets lookup failed",
			"title", hint.Title, "year", hint.Year, "error", err)
		return
	}
	m.logger.Debug("match: imdb datasets candidates",
		"title", hint.Title, "year", hint.Year, "count", len(candidates))
	scored := make([]Candidate, 0, len(candidates))
	confident := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		reference := c.Matched_title
		if reference == "" {
			reference = c.Title
		}
		score := score_match(hint.Title, hint.Year, reference, c.Year)
		m.logger.Debug("match: imdb datasets candidate",
			"imdb_id", c.Imdb_id, "title", reference, "year", c.Year, "score", score)
		candidate := Candidate{
			Source:        "imdb-datasets",
			Imdb_id:       c.Imdb_id,
			Title:         c.Title,
			Matched_title: reference,
			Year:          c.Year,
			Score:         score,
			Votes:         c.Votes,
			Genres:        c.Genres,
		}
		scored = append(scored, candidate)
		// Approximate candidates stay in the manual picker, but need a higher
		// score before they can be accepted automatically.
		if !c.Fuzzy || score >= fuzzy_min_confidence {
			confident = append(confident, candidate)
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return better_candidate(scored[i], scored[j]) })
	sort.SliceStable(confident, func(i, j int) bool { return better_candidate(confident[i], confident[j]) })
	scored = dedupe_candidates(scored)
	confident = dedupe_candidates(confident)
	// Later hints often hold the real title while earlier, noisier readings only
	// produced weak prefix hits, so keep the strongest candidates across every
	// hint instead of letting the first hint's shortlist crowd them out.
	merged := merge_candidates(result.Candidates, scored)
	sort.SliceStable(merged, func(i, j int) bool { return better_candidate(merged[i], merged[j]) })
	result.Candidates = top_candidates(dedupe_candidates(merged), max_candidates)
	if result.Matched || len(confident) == 0 {
		return
	}

	best := confident[0]
	if best.Score < m.min_confidence {
		m.logger.Debug("match: offline below threshold",
			"title", hint.Title, "best_score", best.Score, "min_confidence", m.min_confidence)
		return
	}
	// An exact-title tie between two different IMDb ids (a classic and its
	// remake, both using the same localized title) is resolved by vote count
	// when the file name gives no year. Equally voted ties stay for manual
	// review instead of guessing.
	if len(confident) > 1 && confident[1].Score >= best.Score && confident[1].Votes >= best.Votes {
		m.logger.Debug("match: offline ambiguous", "title", hint.Title,
			"best_score", best.Score, "tie_score", confident[1].Score)
		return
	}
	// A file matched through a localized AKA is named after that AKA; a file
	// matched through the primary or original title keeps that spelling.
	result_title := best.Matched_title
	if result_title == "" {
		result_title = best.Title
	}
	m.logger.Debug("match: offline accepted", "title", result_title, "year", best.Year,
		"score", best.Score, "imdb_id", best.Imdb_id)
	result.Matched = true
	result.Confidence = best.Score
	result.Source = "imdb-datasets"
	result.Imdb_id = best.Imdb_id
	result.Title = result_title
	if best.Title != "" && best.Title != result_title {
		result.Original_title = best.Title
	}
	result.Year = best.Year
	result.Genres = best.Genres
}

// better_candidate orders candidates by score and, for equal scores, by IMDb
// vote count so a well-known original wins over an obscure remake when a
// localized title matches both exactly.
func better_candidate(a, b Candidate) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.Votes > b.Votes
}

// merge_candidates appends extra candidates to existing, dropping duplicates
// while preserving the original order.
func merge_candidates(existing, extra []Candidate) []Candidate {
	seen := make(map[string]bool, len(existing)+len(extra))
	for _, c := range existing {
		seen[candidate_key(c)] = true
	}
	for _, c := range extra {
		key := candidate_key(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		existing = append(existing, c)
	}
	return existing
}

func dedupe_candidates(candidates []Candidate) []Candidate {
	if len(candidates) < 2 {
		return candidates
	}
	seen := make(map[string]bool, len(candidates))
	out := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		key := candidate_identity(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

func candidate_identity(c Candidate) string {
	if c.Imdb_id != "" {
		return c.Source + "|imdb|" + c.Imdb_id
	}
	if c.Tmdb_id != 0 {
		return c.Source + "|tmdb|" + strconv.Itoa(c.Tmdb_id)
	}
	return candidate_key(c)
}

func candidate_key(c Candidate) string {
	// strconv.Itoa avoids the reflection/boxing of fmt.Sprintf for primitive
	// fields, which matters when many candidates are merged.
	return c.Source + "|" + strconv.Itoa(c.Tmdb_id) + "|" + c.Imdb_id + "|" + c.Title + "|" + strconv.Itoa(c.Year)
}

// Enrich_by_tmdb builds a matched result for a specific TMDB id and media type.
// It backs manual re-matching from the web UI.
func (m *Matcher) Enrich_by_tmdb(ctx context.Context, media_type scanner.Media_type, tmdb_id int) (*Result, error) {
	result := &Result{Media_type: media_type}
	if media_type == scanner.Series {
		if err := m.fill_from_tv_id(ctx, result, tmdb_id); err != nil {
			return nil, err
		}
	} else {
		if err := m.fill_from_movie_id(ctx, result, tmdb_id); err != nil {
			return nil, err
		}
	}
	result.Matched = true
	result.Confidence = 1
	result.Source = "manual"
	return result, nil
}

// Enrich_by_imdb resolves an IMDb id through TMDB and builds a matched result.
func (m *Matcher) Enrich_by_imdb(ctx context.Context, media_type scanner.Media_type, imdb_id string) (*Result, error) {
	result := &Result{Media_type: media_type, Imdb_id: imdb_id}
	_, meta := m.source()
	found, err := meta.Find_by_imdb(ctx, imdb_id)
	if err != nil {
		return nil, err
	}
	if media_type == scanner.Series && len(found.Tv_results) > 0 {
		if err := m.fill_from_tv_id(ctx, result, found.Tv_results[0].Id); err != nil {
			return nil, err
		}
	} else if len(found.Movie_results) > 0 {
		if err := m.fill_from_movie_id(ctx, result, found.Movie_results[0].Id); err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("no TMDB match for imdb id %s", imdb_id)
	}
	result.Matched = true
	result.Confidence = 1
	result.Source = "manual"
	return result, nil
}

// Resolve_by_imdb_offline resolves an IMDb id against the attached offline
// index, building a matched result without any TMDB access. It reports false
// when no offline source is attached or the id is unknown to it.
func (m *Matcher) Resolve_by_imdb_offline(ctx context.Context, imdb_id string) (*Result, bool) {
	ref := m.offline.Load()
	if ref == nil {
		return nil, false
	}
	resolver, ok := ref.src.(Offline_resolver)
	if !ok {
		return nil, false
	}
	return resolver.Lookup(ctx, imdb_id)
}

// enrich fills a hash-matched result with full metadata from TMDB, resolving
// by TMDB id first and falling back to the IMDb id.
func (m *Matcher) enrich(ctx context.Context, result *Result) error {
	series := result.Media_type == scanner.Series
	if result.Tmdb_id > 0 {
		if series {
			return m.fill_from_tv_id(ctx, result, result.Tmdb_id)
		}
		return m.fill_from_movie_id(ctx, result, result.Tmdb_id)
	}
	if result.Imdb_id == "" {
		return nil
	}
	_, meta := m.source()
	found, err := meta.Find_by_imdb(ctx, result.Imdb_id)
	if err != nil {
		return err
	}
	if series && len(found.Tv_results) > 0 {
		result.Tmdb_id = found.Tv_results[0].Id
		return m.fill_from_tv_id(ctx, result, result.Tmdb_id)
	}
	if len(found.Movie_results) > 0 {
		result.Tmdb_id = found.Movie_results[0].Id
		return m.fill_from_movie_id(ctx, result, result.Tmdb_id)
	}
	return nil
}

func (m *Matcher) fill_from_movie_id(ctx context.Context, result *Result, id int) error {
	_, meta := m.source()
	details, err := meta.Movie_details(ctx, id)
	if err != nil {
		return err
	}
	result.Media_type = scanner.Movie
	result.Tmdb_id = details.Id
	if details.Imdb_id != "" {
		result.Imdb_id = details.Imdb_id
	}
	result.Title = details.Title
	result.Original_title = details.Original_title
	result.Year = tmdb.Year_from_date(details.Release_date)
	result.Overview = details.Overview
	result.Rating = details.Vote_average
	result.Vote_count = details.Vote_count
	result.Genres = genre_names(details.Genres)
	result.Runtime_minutes = details.Runtime
	result.Poster_path = details.Poster_path
	return nil
}

func (m *Matcher) fill_from_tv_id(ctx context.Context, result *Result, id int) error {
	_, meta := m.source()
	details, err := meta.Tv_details(ctx, id)
	if err != nil {
		return err
	}
	result.Media_type = scanner.Series
	result.Tmdb_id = details.Id
	if details.Imdb_id != "" {
		result.Imdb_id = details.Imdb_id
	}
	result.Title = details.Name
	result.Original_title = details.Original_name
	result.Year = tmdb.Year_from_date(details.First_air_date)
	result.Overview = details.Overview
	result.Rating = details.Vote_average
	result.Vote_count = details.Vote_count
	result.Genres = genre_names(details.Genres)
	result.Number_of_seasons = details.Number_of_seasons
	result.Number_of_episodes = details.Number_of_episodes
	result.First_air_date = details.First_air_date
	result.Last_air_date = details.Last_air_date
	result.Poster_path = details.Poster_path
	return nil
}

// pick_feature chooses the feature whose type matches the file kind, preferring
// the most-downloaded entry. It falls back to the first feature when no type
// matches.
func pick_feature(features []opensubtitles.Feature, kind scanner.Media_type) (opensubtitles.Feature, bool) {
	if len(features) == 0 {
		return opensubtitles.Feature{}, false
	}
	want_series := kind == scanner.Series
	best := -1
	for i, f := range features {
		is_series := f.Feature_type == "episode" || f.Feature_type == "tvshow"
		if is_series != want_series {
			continue
		}
		if best == -1 || f.Download_count > features[best].Download_count {
			best = i
		}
	}
	if best == -1 {
		return features[0], true
	}
	return features[best], true
}

func media_type_for_feature(f opensubtitles.Feature) scanner.Media_type {
	if f.Feature_type == "episode" || f.Feature_type == "tvshow" {
		return scanner.Series
	}
	return scanner.Movie
}

func genre_names(genres []tmdb.Genre) []string {
	out := make([]string, 0, len(genres))
	for _, g := range genres {
		if g.Name != "" {
			out = append(out, g.Name)
		}
	}
	return out
}

func top_candidates(candidates []Candidate, n int) []Candidate {
	if len(candidates) <= n {
		return candidates
	}
	return candidates[:n]
}
