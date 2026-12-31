// Package matching runs title matching as a separate background job over the
// catalog, decoupled from scanning. Scanning persists files offline (storing
// each file's OpenSubtitles hash); matching then looks every "needs_lookup"
// entry up through the hash, TMDB search, and the offline IMDb datasets, and
// enriches series episode titles from title.episode.
package matching

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/imdb_datasets"
	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scan"
	"github.com/cybersouris/tomovee/internal/scanner"
)

// Progress reports one entry as the job processes it.
type Progress struct {
	Phase     string
	Title     string
	Total     int
	Done      int
	Matched   int
	Unmatched int
	Errors    int
}

// Result summarizes a completed matching run.
type Result struct {
	Total     int
	Matched   int
	Unmatched int
	// Candidates is how many ambiguous matches were left for manual review.
	Candidates int
	Errors     []string
}

// Matching runs the background matching job.
type Matching struct {
	store    *database.Store
	matcher  *matcher.Matcher
	datasets atomic.Pointer[imdb_datasets.Index]
	logger   *slog.Logger
	// mergeMu serializes match persistence so two parallel workers that find
	// the same external id for different entries cannot race to deduplicate.
	mergeMu sync.Mutex
}

// New builds a Matching service. datasets may be nil when no offline dataset
// is loaded yet; matcher must not be nil for matching to do anything useful.
func New(store *database.Store, m *matcher.Matcher, datasets *imdb_datasets.Index, logger *slog.Logger) *Matching {
	if logger == nil {
		logger = slog.Default()
	}
	service := &Matching{store: store, matcher: m, logger: logger}
	service.Set_datasets(datasets)
	return service
}

// Set_datasets attaches or replaces the offline dataset used to fill episode
// titles. A nil source disables it. It is safe to call while matching jobs are
// running, so a dataset that finished loading in the background can activate
// without restarting the service.
func (m *Matching) Set_datasets(index *imdb_datasets.Index) {
	if index == nil {
		m.datasets.Store(nil)
		return
	}
	m.datasets.Store(index)
}

// Run matches every catalog entry that is waiting for a lookup and reports
// per-entry progress. It is safe to call concurrently with scans because it
// only reads the database and the persisted hashes the scans wrote.
func (m *Matching) Run(ctx context.Context, libraries []string, progress func(Progress)) (*Result, error) {
	entries, err := m.store.List_catalog_entries(ctx, database.Catalog_filter{
		Status:    "needs_lookup",
		Sort:      "added",
		Libraries: libraries,
	})
	if err != nil {
		return nil, err
	}
	return m.run_entries(ctx, entries, false, progress), nil
}

// Run_rematch re-runs the automatic matcher over every entry that has a known
// title — matched or waiting for a lookup — so a refreshed or fixed matching
// source can update metadata (genres included) without waiting for a re-scan.
// Entries that still match confidently are re-persisted; the rest are left
// exactly as they were. Truly missing entries (deleted files) are left out so
// they are not reported as fresh match failures.
func (m *Matching) Run_rematch(ctx context.Context, libraries []string, progress func(Progress)) (*Result, error) {
	entries, err := m.store.List_catalog_entries(ctx, database.Catalog_filter{
		Statuses:  []string{"matched", "needs_lookup"},
		Sort:      "added",
		Libraries: libraries,
	})
	if err != nil {
		return nil, err
	}
	return m.run_entries(ctx, entries, false, progress), nil
}

// Run_force_rematch throws away every match already found and re-runs the
// matcher over every entry from the start. Unlike Run_rematch, an entry the
// matcher can no longer match confidently is not left as it was: its stale
// match is dropped (status back to needs_lookup, matched metadata cleared) and
// its title falls back to the name a scan would have derived from the files.
// It backs the WebUI's force rematch, used after a matcher change when the
// previously accepted matches can no longer be trusted.
func (m *Matching) Run_force_rematch(ctx context.Context, libraries []string, progress func(Progress)) (*Result, error) {
	entries, err := m.store.List_catalog_entries(ctx, database.Catalog_filter{
		Statuses:  []string{"matched", "needs_lookup"},
		Sort:      "added",
		Libraries: libraries,
	})
	if err != nil {
		return nil, err
	}
	return m.run_entries(ctx, entries, true, progress), nil
}

// run_entries matches a bounded worker pool over the given entries and reports
// per-entry progress, ending with a "done" phase so SSE subscribers know the run
// finished. force drops each entry's previous match before applying the new
// result, while matching itself uses the exact same lookup names as a
// single-entry retry. See Run_force_rematch.
func (m *Matching) run_entries(ctx context.Context, entries []database.Catalog_entry, force bool, progress func(Progress)) *Result {
	result := &Result{}
	result.Total = len(entries)

	// The offline dataset, when attached, is its own SQLite database, so the
	// FTS searches it serves can run concurrently. Match entries in parallel
	// with a bounded worker pool sized to the CPU count so the hash, search,
	// and offline lookups overlap instead of serializing.
	num_workers := runtime.NumCPU()
	if num_workers < 1 {
		num_workers = 1
	}
	if n := len(entries); n > 0 && n < num_workers {
		num_workers = n
	}

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		done      int
		matched   int
		unmatched int
	)
	jobs := make(chan database.Catalog_entry)
	for i := 0; i < num_workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for entry := range jobs {
				ok, cands, err := m.match_entry(ctx, entry, force)
				if err != nil {
					m.logger.Warn("matching: entry failed", "title", entry.Title, "error", err)
				}
				mu.Lock()
				if err != nil {
					result.Errors = append(result.Errors, entry.Title+": "+err.Error())
				} else if ok {
					matched++
					result.Matched++
				} else {
					unmatched++
					result.Unmatched++
					result.Candidates += cands
				}
				done++
				p := Progress{
					Phase:     "file",
					Title:     entry.Title,
					Total:     result.Total,
					Done:      done,
					Matched:   result.Matched,
					Unmatched: result.Unmatched,
					Errors:    len(result.Errors),
				}
				mu.Unlock()
				if progress != nil {
					progress(p)
				}
			}
		}()
	}
send_loop:
	for _, entry := range entries {
		select {
		case jobs <- entry:
		case <-ctx.Done():
			break send_loop
		}
	}
	close(jobs)
	wg.Wait()
	if progress != nil {
		progress(Progress{
			Phase:     "done",
			Total:     result.Total,
			Done:      done,
			Matched:   result.Matched,
			Unmatched: result.Unmatched,
			Errors:    len(result.Errors),
		})
	}
	return result
}

// match_entry identifies one catalog entry and persists the result. It uses
// the largest stored version so the OpenSubtitles hash can be looked up without
// touching the file again. When force is set the entry's previous match is
// dropped before applying the new result, without changing the lookup names:
// a forced pass therefore sees exactly what a single-entry retry sees, and an
// ambiguous result leaves its candidate shortlist behind for manual review.
// It returns whether a match was applied and how many candidates were stored.
func (m *Matching) match_entry(ctx context.Context, entry database.Catalog_entry, force bool) (bool, int, error) {
	version, ok, err := m.largest_version(ctx, entry)
	if err != nil {
		return false, 0, err
	}
	var match *matcher.Result
	if ok {
		kind := scanner.Movie
		if entry.Media_type == "series" {
			kind = scanner.Series
		}
		match = m.matcher.Match(ctx, match_input(version, kind, lookup_names(entry, version)))
		m.logger.Debug("matching: entry done",
			"title", entry.Title, "matched", match.Matched, "source", match.Source)
	}
	if force {
		if err := m.reset_for_force(ctx, entry, version, ok); err != nil {
			return false, 0, err
		}
	}
	if !ok {
		return false, 0, nil
	}
	if !match.Matched {
		// Entries that keep an accepted match (a plain rematch of a matched
		// title) are left exactly as they were; every pending entry gets the
		// shortlist its match attempt produced, just like a single-entry retry.
		if !force && entry.Matched {
			return false, 0, nil
		}
		if err := m.store.Replace_candidates(ctx, entry.Id, Candidates_to_db(entry.Media_type, match.Candidates)); err != nil {
			return false, 0, err
		}
		return false, len(match.Candidates), nil
	}
	if err := m.apply_match(ctx, entry, match); err != nil {
		return false, 0, err
	}
	return true, 0, nil
}

// reset_for_force drops match-derived state and restores the title/year a scan
// would have derived from the files, so an entry that stays unmatched falls back
// to its raw name instead of the title of the match it just lost.
func (m *Matching) reset_for_force(ctx context.Context, entry database.Catalog_entry, version database.Version, ok bool) error {
	title, year := entry.Title, entry.Release_year
	if ok {
		title, year = scanned_title_year(entry, version)
	}
	if title == "" {
		title = entry.Title
	}
	return m.store.Reset_entry_match(ctx, entry.Id, title, year)
}

// merge_duplicate_entry folds two catalog entries that resolve to the same
// external id into one, since the unique index on catalog_entry.imdb_id (and
// tmdb_id) forbids storing the id twice. The lower-id entry survives; every
// file of the higher-id entry moves to it. It reports whether entry itself was
// folded into another row, in which case the caller must skip updating it.
func (m *Matching) merge_duplicate_entry(ctx context.Context, entry database.Catalog_entry, match *matcher.Result) (bool, error) {
	other, err := m.store.Find_entry_by_external_id(ctx, match.Imdb_id, int64(match.Tmdb_id), entry.Id)
	if err != nil || other == 0 {
		return false, err
	}
	existing, err := m.store.Get_catalog_entry(ctx, other)
	if err != nil {
		return false, err
	}
	if existing == nil || existing.Media_type != entry.Media_type {
		return false, nil
	}
	if entry.Id > other {
		m.logger.Info("matching: merging duplicate catalog entry",
			"source", entry.Id, "target", other, "imdb_id", match.Imdb_id, "tmdb_id", match.Tmdb_id)
		return true, m.store.Merge_catalog_entries(ctx, entry.Id, other)
	}
	m.logger.Info("matching: merging duplicate catalog entry",
		"source", other, "target", entry.Id, "imdb_id", match.Imdb_id, "tmdb_id", match.Tmdb_id)
	return false, m.store.Merge_catalog_entries(ctx, other, entry.Id)
}

func (m *Matching) apply_match(ctx context.Context, entry database.Catalog_entry, match *matcher.Result) error {
	m.mergeMu.Lock()
	defer m.mergeMu.Unlock()
	folded, err := m.merge_duplicate_entry(ctx, entry, match)
	if err != nil {
		return err
	}
	if folded {
		return nil
	}
	updated := scan.Catalog_entry_from_match(match)
	updated.Id = entry.Id
	if err := m.store.Update_catalog_entry(ctx, entry.Id, updated); err != nil {
		return err
	}
	// A title is matched exactly when one of its files is, so the accepted match
	// is written onto the files this entry owns.
	if err := m.store.Set_entry_files_status(ctx, entry.Id, "matched"); err != nil {
		return err
	}
	// A decided title no longer offers a picker, so drop any stored shortlist.
	if err := m.store.Clear_candidates(ctx, entry.Id); err != nil {
		return err
	}
	if entry.Media_type == "series" {
		if err := m.enrich_series(ctx, entry.Id, match); err != nil {
			m.logger.Warn("matching: episode enrichment failed", "title", entry.Title, "error", err)
		}
	}
	return nil
}

// Candidates_to_db maps matcher candidates (which carry no media type) onto
// persisted candidate rows tagged with the entry's media type.
func Candidates_to_db(media_type string, candidates []matcher.Candidate) []database.Candidate {
	rows := make([]database.Candidate, 0, len(candidates))
	for _, c := range candidates {
		rows = append(rows, database.Candidate{
			Tmdb_id: c.Tmdb_id, Imdb_id: c.Imdb_id, Title: c.Title, Year: c.Year,
			Media_type: media_type, Score: c.Score, Overview: c.Overview, Poster_path: c.Poster_path,
			Matched_title: c.Matched_title,
		})
	}
	return rows
}

// lookup_name returns the string that names an entry for the matcher, and
// whether it should be read as a folder name. A movie is named by its own file.
// A series is not: an episode file name says nothing about the show ("Part 3",
// "S01E07.mkv", a scene release of one episode), so the show is looked up by the
// folder it lives in, which is what actually names it, and by the title the
// catalog already recorded for the entry — the scanner derives that title from
// the same folder. This only applies to library-scanned rows, whose file paths
// are stored relative to the library root; for them a parent of "." (episodes
// directly in the root) means there is no show folder. Legacy rows with
// absolute paths keep the entry title, since their root — and thus whether the
// parent folder really names a show — is unknown.
func lookup_name(entry database.Catalog_entry, version database.Version) (name string, from_folder bool) {
	if entry.Media_type != "series" {
		return filepath.Base(version.File_path), false
	}
	if !filepath.IsAbs(version.File_path) {
		if folder := scanner.Series_folder_name(version.File_path); folder != "" {
			return folder, true
		}
	}
	if entry.Title != "" {
		return entry.Title, true
	}
	return filepath.Base(version.File_path), false
}

// lookup_names returns every plausible name for an entry, most likely first.
// A series usually has one name — its show folder — but the folder and the
// title the catalog recorded for the entry can disagree: a show folder may be
// an abbreviation of the show the entry is named after, or a re-titled release
// of it. Either reading may be the real one, so the matcher tries each in turn
// instead of committing to the folder. A directory may also be misspelled or
// renamed entirely while the episode file itself carries the correct show
// name, so the file name is tried as another reading for series. When the
// episode file's show name expands the abbreviated folder name on a word
// boundary ("Miami" → "Miami Vice"), that fuller reading goes first. A movie,
// and a series with no show folder, still has a single name.
func lookup_names(entry database.Catalog_entry, version database.Version) []name_reading {
	primary, from_folder := lookup_name(entry, version)
	names := []name_reading{{name: primary, folder: from_folder}}
	if entry.Media_type != "series" {
		return names
	}
	base := filepath.Base(version.File_path)
	file_reading := name_reading{name: base, folder: false}
	// A short show folder often abbreviates the show while the episode file
	// spells it out ("Miami/" vs "Miami Vice - S01E23 - ..."). When the parsed
	// show name from the file expands the folder's name on a word boundary,
	// prefer the fuller reading: the short name can otherwise match an unrelated
	// show as a suffix ("CSI: Miami") before the real title is ever searched.
	if folder_hint := matcher.Parse_foldername(primary); folder_hint.Title != "" {
		if base_hint := matcher.Parse_filename(base); base_hint.Is_series && expands_title(folder_hint.Title, base_hint.Title) {
			names = []name_reading{file_reading, {name: primary, folder: from_folder}}
		}
	}
	if entry.Title != "" {
		// The title is a second reading only when it names something the primary
		// name does not already say.
		if title := strings.TrimSpace(entry.Title); title != "" && title != primary {
			names = append(names, name_reading{name: title, folder: true})
		}
	}
	// The episode file name may carry the correct show name even when the
	// containing folder is misspelled or renamed. Try it as well when it names
	// something different from what we've already queued.
	if base != "" && base != primary && !has_name_reading(names, file_reading) {
		names = append(names, file_reading)
	}
	return names
}

// expands_title reports whether long starts with short followed by a word
// boundary, i.e. long is a more specific form of short ("Miami" → "Miami Vice").
func expands_title(short, long string) bool {
	short = strings.ToLower(strings.TrimSpace(short))
	long = strings.ToLower(strings.TrimSpace(long))
	if short == "" || len(long) <= len(short)+1 {
		return false
	}
	if !strings.HasPrefix(long, short) {
		return false
	}
	next := long[len(short)]
	return next == ' ' || next == ':' || next == '-'
}

func has_name_reading(names []name_reading, candidate name_reading) bool {
	for _, n := range names {
		if n == candidate {
			return true
		}
	}
	return false
}

// name_reading is one way to name an entry for the matcher: the string, and
// whether it should be read as a folder name.
type name_reading struct {
	name   string
	folder bool
}

// match_input builds the matcher input for an entry's file, carrying both of
// lookup_names' readings so the matcher can try each.
func match_input(version database.Version, kind scanner.Media_type, names []name_reading) matcher.Input {
	input := matcher.Input{
		Path:        version.File_path,
		File_name:   names[0].name,
		Folder_name: names[0].folder,
		Hash:        version.Hash,
		Kind:        kind,
	}
	if len(names) > 1 {
		input.Alt_file_name = names[1].name
		input.Alt_folder_name = names[1].folder
	}
	if len(names) > 2 {
		input.Alt2_file_name = names[2].name
		input.Alt2_folder_name = names[2].folder
	}
	return input
}

// scanned_title_year reconstructs the title and release year a scan would have
// stored for an entry, so a forced rematch that leaves an entry unmatched falls
// back to its raw name instead of the title of the match it dropped. It mirrors
// scan.catalog_entry_from: a movie is named by its file; a series is named by the
// folder that names the show — but only for library-scanned rows, whose paths
// are relative, since an absolute path's show folder cannot be told apart from
// the library root — and otherwise by its file. Series store no year, since the
// folder is their grouping key and the matcher fills the real one.
func scanned_title_year(entry database.Catalog_entry, version database.Version) (string, int) {
	base := filepath.Base(version.File_path)
	fallback := func() string {
		name := strings.TrimSuffix(base, filepath.Ext(base))
		if name == "" {
			return entry.Title
		}
		return name
	}
	if entry.Media_type == "series" {
		if !filepath.IsAbs(version.File_path) {
			if folder := scanner.Series_folder_name(version.File_path); folder != "" {
				if hint := matcher.Parse_foldername(folder); hint.Title != "" {
					return hint.Title, 0
				}
				return folder, 0
			}
		}
		if hint := matcher.Parse_filename(base); hint.Title != "" {
			return hint.Title, 0
		}
		return fallback(), 0
	}
	hint := matcher.Parse_filename(base)
	if hint.Title == "" {
		return fallback(), hint.Year
	}
	return hint.Title, hint.Year
}

// largest_version picks the biggest stored file for an entry, walking series
// episodes when the entry groups them.
func (m *Matching) largest_version(ctx context.Context, entry database.Catalog_entry) (database.Version, bool, error) {
	if entry.Media_type == "series" {
		// One query instead of one per episode; versions come back ordered by
		// descending size, so the first one is the largest.
		versions, err := m.store.List_versions_for_series_entry(ctx, entry.Id)
		if err != nil {
			return database.Version{}, false, err
		}
		if len(versions) == 0 {
			return database.Version{}, false, nil
		}
		return versions[0], true, nil
	}
	versions, err := m.store.List_versions_for_entry(ctx, entry.Id)
	if err != nil {
		return database.Version{}, false, err
	}
	if len(versions) == 0 {
		return database.Version{}, false, nil
	}
	return versions[0], true, nil
}

// enrich_series stores show-level metadata and offline episode titles for a
// matched series. Episode titles and air-date years come from title.episode
// resolved through title.basics when the offline dataset is loaded.
func (m *Matching) enrich_series(ctx context.Context, entry_id int64, match *matcher.Result) error {
	meta := database.Series_metadata{
		Catalog_entry_id: entry_id,
		First_air_date:   match.First_air_date,
		Last_air_date:    match.Last_air_date,
		Num_seasons:      match.Number_of_seasons,
		Num_episodes:     match.Number_of_episodes,
	}
	if err := m.store.Upsert_series_metadata(ctx, meta); err != nil {
		return err
	}
	// Enriching a series means the show is matched; that state lives on its
	// files, so record it here too. A decided title no longer offers a picker,
	// so its pending shortlist is dropped.
	if err := m.store.Set_entry_files_status(ctx, entry_id, "matched"); err != nil {
		return err
	}
	if err := m.store.Clear_candidates(ctx, entry_id); err != nil {
		return err
	}

	episodes, err := m.store.List_episodes(ctx, entry_id)
	if err != nil {
		return err
	}
	datasets := m.datasets.Load()
	if datasets == nil {
		return nil
	}
	parent := match.Imdb_id
	if parent == "" {
		return nil
	}
	episode_titles := make(map[[2]int]imdb_datasets.Episode_title, len(episodes))
	for _, et := range datasets.Episodes_titles(parent) {
		episode_titles[[2]int{et.Season, et.Episode}] = et
	}

	for _, episode := range episodes {
		if et, ok := episode_titles[[2]int{episode.Season_number, episode.Episode_number}]; ok {
			episode.Title = et.Primary_title
		}
		if _, err := m.store.Upsert_episode(ctx, episode); err != nil {
			return err
		}
	}
	return nil
}

// Enrich_episodes is a convenience for the manual re-match handler: given a
// freshly matched series entry, it stores show-level metadata and fills
// episode titles from the offline dataset when available.
func (m *Matching) Enrich_episodes(ctx context.Context, entry_id int64, match *matcher.Result) error {
	if match.Media_type != scanner.Series {
		return nil
	}
	return m.enrich_series(ctx, entry_id, match)
}

// Rematch_one re-runs automatic matching for a single catalog entry. When the
// matcher is confident it persists the result exactly like a background pass
// would. When the match stays ambiguous it returns the candidate shortlist
// without persisting anything, so the caller can let the user choose.
func (m *Matching) Rematch_one(ctx context.Context, entry_id int64) (applied bool, candidates []matcher.Candidate, err error) {
	entry, err := m.store.Get_catalog_entry(ctx, entry_id)
	if err != nil {
		return false, nil, err
	}
	if entry == nil {
		return false, nil, nil
	}
	version, ok, err := m.largest_version(ctx, *entry)
	if err != nil {
		return false, nil, err
	}
	if !ok {
		return false, nil, nil
	}
	kind := scanner.Movie
	if entry.Media_type == "series" {
		kind = scanner.Series
	}
	result := m.matcher.Match(ctx, match_input(version, kind, lookup_names(*entry, version)))
	if result == nil || !result.Matched {
		if result == nil {
			return false, nil, nil
		}
		return false, result.Candidates, nil
	}
	if err := m.apply_match(ctx, *entry, result); err != nil {
		return false, nil, err
	}
	return true, nil, nil
}

// Reclassify flips a single catalog entry between series and movie (or the
// other way around) and immediately re-runs automatic matching under the new
// media type, persisting the new classification exactly like a background pass
// would. It is what the web UI calls when the user decides a catalog title was
// recorded with the wrong media type. Flipping a movie into a series first
// groups it with the rest of its show folder: sibling movie entries that sit
// under the same directory tree are folded into one series and the drained
// entries are dropped. Confident matches are persisted; ambiguous ones return
// the candidate shortlist for the user to pick from. The returned target_id is
// the catalog entry that ended up as the series (it can differ from entry_id
// when an existing show entry absorbed the re-typed one).
func (m *Matching) Reclassify(ctx context.Context, entry_id int64, as_series bool) (target_id int64, applied bool, candidates []matcher.Candidate, err error) {
	entry, err := m.store.Get_catalog_entry(ctx, entry_id)
	if err != nil {
		return entry_id, false, nil, err
	}
	if entry == nil {
		return entry_id, false, nil, nil
	}
	flipped := *entry
	flipped.Media_type = "movie"
	if as_series {
		flipped.Media_type = "series"
	}
	if entry.Media_type == flipped.Media_type {
		return entry_id, false, nil, nil
	}
	if err := m.store.Update_catalog_entry(ctx, entry_id, flipped); err != nil {
		return entry_id, false, nil, err
	}
	target_id = entry_id
	if as_series {
		target_id, err = m.group_folder_series(ctx, entry_id)
		if err != nil {
			return entry_id, false, nil, err
		}
	} else {
		if err := m.store.Delete_episodes(ctx, entry_id); err != nil {
			return entry_id, false, nil, err
		}
	}
	applied, candidates, err = m.Rematch_one(ctx, target_id)
	return target_id, applied, candidates, err
}

// group_folder_series folds a re-typed series entry together with every other
// entry whose files live under the same show folder, so the folder becomes one
// series instead of many loose titles. The show root is derived from the
// flipped entry's own versions (stepping out of season/special folders); files
// directly in a library root are left alone. When an existing series already
// owns files under the root it becomes the merge target and the re-typed entry
// is drained into it. Movies that still own files outside the root survive.
// Versions that parse as numbered episodes land in episode rows — exactly what
// a scan's folder grouping would have produced — so the series' largest-episode
// matching walk still works. Whatever is left over is numbered into episode rows
// as well, so the re-typed show owns episodes rather than loose files.
func (m *Matching) group_folder_series(ctx context.Context, entry_id int64) (int64, error) {
	libraries, err := m.store.List_libraries(ctx)
	if err != nil {
		return entry_id, err
	}
	root_by_library := make(map[int64]string, len(libraries))
	for _, library := range libraries {
		root_by_library[library.Id] = library.Path
	}

	anchor_versions, err := m.store.List_versions_for_entry(ctx, entry_id)
	if err != nil {
		return entry_id, err
	}
	roots := show_folder_roots(anchor_versions, root_by_library)
	if len(roots) == 0 {
		// No show folder to group around: the re-typed entry's own files still
		// have to end up as episodes.
		return entry_id, m.number_series_versions(ctx, entry_id, anchor_versions)
	}

	owners, err := m.collect_folder_owners(ctx, roots, root_by_library)
	if err != nil {
		return entry_id, err
	}
	if len(owners) == 0 {
		return entry_id, nil
	}

	target := merge_target(owners, entry_id)
	drain := drain_set(owners, entry_id, target)

	loose, err := m.fold_drained_versions(ctx, owners, target, drain)
	if err != nil {
		return entry_id, err
	}
	if err := m.delete_drained_owners(ctx, drain); err != nil {
		return entry_id, err
	}
	if target == entry_id {
		// The flipped entry becomes the show-wide entry; name it after the
		// folder so re-scans group it again instead of spawning a duplicate.
		if err := m.rename_anchor_to_folder(ctx, target, roots[0]); err != nil {
			return entry_id, err
		}
	}
	if err := m.number_series_versions(ctx, target, loose); err != nil {
		return entry_id, err
	}
	return target, nil
}

// owner_bucket groups every file one catalog entry owns under the show folder,
// and remembers whether that entry is already a series.
type owner_bucket struct {
	versions []database.Owned_version
	series   bool
}

// show_folder_roots returns the unique show folders the entry's files sit in;
// files directly under a library root (no show folder) are left out.
func show_folder_roots(versions []database.Version, root_by_library map[int64]string) []string {
	roots := make([]string, 0, 1)
	for _, version := range versions {
		path := root_by_library[version.Library_id]
		if path == "" {
			continue
		}
		root := scanner.Series_root_of(filepath.Join(path, version.File_path))
		if root == filepath.Clean(path) {
			continue // no show folder, files sit directly in the library root
		}
		if !contains_path(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// collect_folder_owners buckets every file under the show folders by its
// owning catalog entry, so the caller can decide which entries to fold
// together. Entries owning no file under the folders are left out.
func (m *Matching) collect_folder_owners(ctx context.Context, roots []string, root_by_library map[int64]string) (map[int64]*owner_bucket, error) {
	owned, err := m.store.List_owned_versions(ctx)
	if err != nil {
		return nil, err
	}
	owners := make(map[int64]*owner_bucket)
	for _, version := range owned {
		path := root_by_library[version.Library_id]
		if path == "" {
			continue
		}
		if !under_any_root(filepath.Join(path, version.File_path), roots) {
			continue
		}
		if version.Entry_id == 0 {
			continue
		}
		b := owners[version.Entry_id]
		if b == nil {
			b = &owner_bucket{}
			owners[version.Entry_id] = b
		}
		b.versions = append(b.versions, version)
		if version.Entry_media_type == database.Media_type_series {
			b.series = true
		}
	}
	return owners, nil
}

// merge_target picks the entry the show folder's files end up under: an
// existing series already owning files there, or the re-typed entry itself
// when no other series is involved.
func merge_target(owners map[int64]*owner_bucket, entry_id int64) int64 {
	for id, b := range owners {
		if b.series && id != entry_id && len(b.versions) > 0 {
			return id
		}
	}
	return entry_id
}

// drain_set marks which owners get folded into the target: every non-series
// under the folder, plus every other owner once an external series is the
// merge target. The target itself is never drained.
func drain_set(owners map[int64]*owner_bucket, entry_id, target int64) map[int64]bool {
	drain := make(map[int64]bool)
	for id, b := range owners {
		if b.series || id == entry_id {
			continue
		}
		drain[id] = true
	}
	if target != entry_id {
		for id := range owners {
			if id != target {
				drain[id] = true
			}
		}
	}
	return drain
}

// fold_drained_versions folds every file of a drained entry, plus the anchor's
// own files when it re-uses the freshly flipped row, into the target series.
// Files the target already placed on its episodes are left where the user or a
// scan put them. It returns the files that ended up on no episode row.
func (m *Matching) fold_drained_versions(ctx context.Context, owners map[int64]*owner_bucket, target int64, drain map[int64]bool) ([]database.Version, error) {
	loose := make([]database.Version, 0, 8)
	for id, b := range owners {
		if id != target && !drain[id] {
			continue
		}
		for _, version := range b.versions {
			if id == target && version.Episode_id != 0 {
				continue
			}
			numbered, err := m.fold_series_version(ctx, target, version)
			if err != nil {
				return nil, err
			}
			if !numbered {
				loose = append(loose, database.Version{
					Id: version.Version_id, File_path: version.File_path, Mtime: version.Mtime,
				})
			}
		}
	}
	return loose, nil
}

// delete_drained_owners removes drained entries that no longer own any file;
// one still holding files outside the folder is left alone.
func (m *Matching) delete_drained_owners(ctx context.Context, drain map[int64]bool) error {
	for id := range drain {
		versions, err := m.store.List_versions_for_entry(ctx, id)
		if err != nil {
			return err
		}
		if len(versions) > 0 {
			continue // the entry still owns files outside the folder, leave it alone
		}
		if err := m.store.Delete_catalog_entry(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// rename_anchor_to_folder names the show-wide entry after its folder so
// re-scans group it again instead of spawning a duplicate.
func (m *Matching) rename_anchor_to_folder(ctx context.Context, target_id int64, root string) error {
	anchor, err := m.store.Get_catalog_entry(ctx, target_id)
	if err != nil {
		return err
	}
	folder := matcher.Parse_foldername(filepath.Base(root))
	if anchor == nil || folder.Title == "" || anchor.Title == folder.Title {
		return nil
	}
	anchor.Title = folder.Title
	anchor.Release_year = 0
	return m.store.Update_catalog_entry(ctx, target_id, *anchor)
}

// fold_series_version moves one stored file under a series' show folder. Files
// that parse as numbered episodes become episode rows; everything else attaches
// directly to the show, mirroring the scanner's folder grouping. It reports
// whether the file ended up on an episode row.
func (m *Matching) fold_series_version(ctx context.Context, target_id int64, version database.Owned_version) (bool, error) {
	hint := matcher.Parse_filename(filepath.Base(version.File_path))
	if hint.Is_series && hint.Episode > 0 {
		episode_id, err := m.store.Upsert_episode(ctx, database.Episode{
			Catalog_entry_id: target_id,
			Season_number:    hint.Season,
			Episode_number:   hint.Episode,
		})
		if err != nil {
			return false, err
		}
		return true, m.store.Move_version_to_episode(ctx, version.Version_id, episode_id)
	}
	return false, m.store.Move_version_to_entry(ctx, version.Version_id, target_id)
}

// default_series_season is the season a show's files are numbered into when
// they sit straight in the show folder, which names no season of its own.
const default_series_season = 1

// number_series_versions gives episode rows to files that carry no episode
// number of their own, so a title re-typed into a series owns episodes instead
// of loose files. Nothing can say which episode a file is, so the numbers are a
// best guess: files keep the order they were added in (modification time, then
// natural file name), take the season their folder declares, and continue after
// the highest number the season already uses so no numbered episode is
// overwritten. Files under an extras or specials folder become season 0. The
// guess is only a starting point — the user can move a file to the right
// episode afterwards.
func (m *Matching) number_series_versions(ctx context.Context, entry_id int64, versions []database.Version) error {
	if len(versions) == 0 {
		return nil
	}
	episodes, err := m.store.List_episodes(ctx, entry_id)
	if err != nil {
		return err
	}
	next := make(map[int]int)
	for _, episode := range episodes {
		if number := episode.Episode_number + 1; number > next[episode.Season_number] {
			next[episode.Season_number] = number
		}
	}

	by_season := make(map[int][]database.Version)
	seasons := make([]int, 0, 2)
	for _, version := range versions {
		season := series_season_of(version.File_path)
		if _, seen := by_season[season]; !seen {
			seasons = append(seasons, season)
			if next[season] < 1 {
				next[season] = 1
			}
		}
		by_season[season] = append(by_season[season], version)
	}
	sort.Ints(seasons)
	for _, season := range seasons {
		files := by_season[season]
		sort.Slice(files, func(i, j int) bool { return ordered_before(files[i], files[j]) })
		for _, version := range files {
			episode_id, err := m.store.Upsert_episode(ctx, database.Episode{
				Catalog_entry_id: entry_id,
				Season_number:    season,
				Episode_number:   next[season],
			})
			if err != nil {
				return err
			}
			next[season]++
			if err := m.store.Move_version_to_episode(ctx, version.Id, episode_id); err != nil {
				return err
			}
		}
	}
	return nil
}

// series_season_of returns the season a file of a re-typed show belongs to: the
// one its container folder names, or the show's first season for files that sit
// in the show folder itself.
func series_season_of(file_path string) int {
	if season, ok := scanner.Season_of(file_path); ok {
		return season
	}
	return default_series_season
}

// ordered_before reports whether the file a comes before the file b when a
// show's episodes are numbered. Files added earlier come first; files sharing a
// modification time fall back to their name, compared the way a human reads it
// so that "part 2" sorts before "part 10". Files with no recorded time keep
// their name order, after the ones that have a time.
func ordered_before(a, b database.Version) bool {
	if a.Mtime != b.Mtime {
		switch {
		case a.Mtime == "":
			return false
		case b.Mtime == "":
			return true
		default:
			return a.Mtime < b.Mtime
		}
	}
	return natural_before(a.File_path, b.File_path)
}

// natural_before compares two paths the way a human reads them: digit runs
// count as numbers rather than as text, so episode 2 comes before episode 10.
func natural_before(a, b string) bool {
	for a != "" && b != "" {
		if is_digit(a[0]) && is_digit(b[0]) {
			a_digits, b_digits := leading_digits(a), leading_digits(b)
			if a_digits != b_digits {
				return less_number(a_digits, b_digits)
			}
			a, b = a[len(a_digits):], b[len(b_digits):]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return a == "" && b != ""
}

func is_digit(c byte) bool { return c >= '0' && c <= '9' }

func leading_digits(s string) string {
	i := 0
	for i < len(s) && is_digit(s[i]) {
		i++
	}
	return s[:i]
}

// less_number compares two digit runs by value, ignoring leading zeros and the
// length they would otherwise give a shorter run.
func less_number(a, b string) bool {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// Split_version_to_movie cuts one stored file out of the entry or episode that
// currently owns it and gives it a movie entry of its own, so files that were
// grouped under the wrong title can be separated into distinct movies. The new
// entry starts waiting for a lookup and the caller is expected to rematch it.
// When the split drains the last file out of the old owner, the owner is
// dropped (its episodes included, since they lost their files too) so the
// catalog does not keep empty ghost rows. It returns the id of the new movie
// entry, or 0 when the version does not exist.
func (m *Matching) Split_version_to_movie(ctx context.Context, version_id int64) (int64, error) {
	version, err := m.store.Get_version(ctx, version_id)
	if err != nil {
		return 0, err
	}
	if version == nil {
		return 0, nil
	}
	owner_id, err := m.version_owner(ctx, version)
	if err != nil {
		return 0, err
	}
	hint := matcher.Parse_filename(filepath.Base(version.File_path))
	title := hint.Title
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(version.File_path), filepath.Ext(version.File_path))
	}
	new_id, err := m.store.Upsert_catalog_entry(ctx, database.Catalog_entry{
		Media_type:   "movie",
		Title:        title,
		Release_year: hint.Year,
	})
	if err != nil {
		return 0, err
	}
	if err := m.store.Move_version_to_entry(ctx, version_id, new_id); err != nil {
		return 0, err
	}
	if err := m.cleanup_old_owner(ctx, version, owner_id, new_id); err != nil {
		return 0, err
	}
	return new_id, nil
}

// Assign_version_to_episode attaches a stored file to the episode a user chose
// for it. The user enters the season and episode numbers directly, so files
// whose names did not parse as episodes can still be placed under a show. The
// owning entry must be a series; the episode row is created on demand and the
// version is moved onto it. It returns the id of the episode, or 0 when the
// version does not exist.
func (m *Matching) Assign_version_to_episode(ctx context.Context, version_id int64, season, episode int) (int64, error) {
	version, err := m.store.Get_version(ctx, version_id)
	if err != nil {
		return 0, err
	}
	if version == nil {
		return 0, nil
	}
	owner_id, err := m.version_owner(ctx, version)
	if err != nil {
		return 0, err
	}
	if owner_id == 0 {
		return 0, nil
	}
	entry, err := m.store.Get_catalog_entry(ctx, owner_id)
	if err != nil {
		return 0, err
	}
	if entry == nil {
		return 0, nil
	}
	if entry.Media_type != "series" {
		return 0, fmt.Errorf("cannot assign version %d to an episode of the %s %q", version_id, entry.Media_type, entry.Title)
	}
	episode_id, err := m.store.Upsert_episode(ctx, database.Episode{
		Catalog_entry_id: owner_id,
		Season_number:    season,
		Episode_number:   episode,
	})
	if err != nil {
		return 0, err
	}
	if err := m.store.Move_version_to_episode(ctx, version_id, episode_id); err != nil {
		return 0, err
	}
	if err := m.cleanup_old_owner(ctx, version, owner_id, owner_id); err != nil {
		return 0, err
	}
	return episode_id, nil
}

// version_owner returns the catalog entry a version currently backs, resolving
// episode-owned files through their episode row.
func (m *Matching) version_owner(ctx context.Context, version *database.Version) (int64, error) {
	if version.Catalog_entry_id != 0 {
		return version.Catalog_entry_id, nil
	}
	if version.Episode_id == 0 {
		return 0, nil
	}
	episode, err := m.store.Get_episode(ctx, version.Episode_id)
	if err != nil {
		return 0, err
	}
	if episode == nil {
		return 0, nil
	}
	return episode.Catalog_entry_id, nil
}

// cleanup_old_owner removes the empty remains of a version's previous owner
// after it was moved out: an episode that lost its only file, and a catalog
// entry that ended up with neither versions nor episodes. Entries that still
// own files or episodes are left untouched.
func (m *Matching) cleanup_old_owner(ctx context.Context, version *database.Version, owner_id, new_id int64) error {
	if version.Episode_id != 0 {
		versions, err := m.store.List_versions_for_episode(ctx, version.Episode_id)
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			if err := m.store.Delete_episode(ctx, version.Episode_id); err != nil {
				return err
			}
		}
	}
	if owner_id == 0 || owner_id == new_id {
		return nil
	}
	versions, err := m.store.List_versions_for_entry(ctx, owner_id)
	if err != nil {
		return err
	}
	if len(versions) > 0 {
		return nil
	}
	episodes, err := m.store.List_episodes(ctx, owner_id)
	if err != nil {
		return err
	}
	if len(episodes) > 0 {
		return nil
	}
	return m.store.Delete_catalog_entry(ctx, owner_id)
}

func contains_path(paths []string, candidate string) bool {
	for _, path := range paths {
		if path == candidate {
			return true
		}
	}
	return false
}

func under_any_root(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
