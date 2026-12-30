// Package scan orchestrates the scanning pipeline: discovery, re-scan
// detection, hashing, ffprobe metadata extraction, and persistence (including
// version grouping). It lives apart from the scanner package because the
// matcher already depends on scanner's classification types; orchestrating both
// here keeps the dependency graph acyclic. Scanning is fully offline: matching
// runs separately (internal/matching) and streams its own progress.
package scan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/metadata"
	"github.com/cybersouris/tomovee/internal/opensubtitles"
	"github.com/cybersouris/tomovee/internal/scanner"
	"github.com/cybersouris/tomovee/internal/thumbnail"
)

// Err_scan_in_progress is returned when a scan cannot start because another
// scan is still running. It lets callers that trigger scans from multiple
// places (the folder watcher, the web API) skip quietly instead of erroring.
var Err_scan_in_progress = errors.New("a scan is already in progress")

// Options configures a Scanner.
type Options struct {
	Exclude_patterns []string
	Min_size_bytes   int64
	// Poster_dir, when set, receives generated frame posters for entries that
	// have no online artwork. Empty disables the fallback.
	Poster_dir string
	Logger     *slog.Logger
	// Progress, when set, receives a snapshot after each processed file and at
	// phase transitions. It must not block for long; it is called synchronously.
	Progress func(Progress)
}

// Progress is a point-in-time report of scanning activity. Match counts are
// deliberately absent: matching now runs as a separate background job. Entries
// is the catalog entry count, reported once the scan is done.
type Progress struct {
	Phase         string
	Path          string
	Files_found   int
	Files_scanned int
	New_files     int
	Skipped       int
	Errors        int
	Entries       int
}

// Result summarizes a completed scan. Entries is how many catalog entries the
// scanned libraries ended up with — the number the matcher will process — so a
// scan of hundreds of files does not look like as many matching jobs.
type Result struct {
	Found   int
	Scanned int
	New     int
	Skipped int
	Missing int
	Entries int
	Errors  []string
}

// Scanner runs the offline scanning pipeline against the persisted catalog.
type Scanner struct {
	store *database.Store
	opts  Options

	run_mu sync.Mutex
	lib_mu map[string]*sync.Mutex

	ffmpeg_warn   sync.Once
	unusable_warn sync.Once

	// probe and hash are seams for testing.
	probe func(context.Context, string) (*metadata.File_info, error)
	hash  func(string) (string, error)
	// extract is a seam for the frame-poster fallback.
	extract func(context.Context, string, float64, string) error
}

// New builds a Scanner.
func New(store *database.Store, opts Options) *Scanner {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	opts.Logger = logger
	return &Scanner{
		store:   store,
		opts:    opts,
		probe:   metadata.Probe,
		hash:    opensubtitles.Compute_hash,
		extract: thumbnail.Extract,
	}
}

// Run executes one full scan of every registered library.
func (s *Scanner) Run(ctx context.Context) (*Result, error) {
	return s.Run_libraries(ctx, nil, s.opts.Progress)
}

// acquire_library_locks returns per-library mutexes for the given names, so
// distinct libraries can be scanned concurrently while two scans of the same
// library still serialize.
func (s *Scanner) acquire_library_locks(names []string) []*sync.Mutex {
	locks := make([]*sync.Mutex, 0, len(names))
	s.run_mu.Lock()
	if s.lib_mu == nil {
		s.lib_mu = make(map[string]*sync.Mutex)
	}
	for _, name := range names {
		if _, ok := s.lib_mu[name]; !ok {
			s.lib_mu[name] = &sync.Mutex{}
		}
	}
	s.run_mu.Unlock()
	for _, name := range names {
		s.run_mu.Lock()
		lock := s.lib_mu[name]
		s.run_mu.Unlock()
		locks = append(locks, lock)
	}
	return locks
}

// Run_libraries runs a scan. When names is non-empty only those libraries are
// scanned (used by the web UI's per-library refresh and folder watching);
// otherwise every registered library is scanned. The progress callback applies
// to this invocation only. Scans are serialized: a call blocks until any
// in-flight scan on this Scanner finishes.
func (s *Scanner) Run_libraries(ctx context.Context, names []string, progress func(Progress)) (*Result, error) {
	return s.scan_with_locks(ctx, names, progress, false)
}

// Force_libraries resets the catalog of the named libraries (or every library
// when names is empty) before scanning them, so files that would otherwise be
// skipped as unchanged are re-probed, re-grouped and re-titled from scratch. It
// backs the WebUI's force rescan, which is used when a scanner or matcher change
// makes the existing entries stale.
func (s *Scanner) Force_libraries(ctx context.Context, names []string, progress func(Progress)) (*Result, error) {
	return s.scan_with_locks(ctx, names, progress, true)
}

func (s *Scanner) scan_with_locks(ctx context.Context, names []string, progress func(Progress), force bool) (*Result, error) {
	// Resolve the requested library names first so per-library locks can be
	// acquired without holding the map lock during a (possibly long) scan.
	libraries, err := s.store.List_libraries(ctx)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	if len(names) > 0 {
		selected := make(map[string]bool, len(names))
		for _, name := range names {
			selected[name] = true
		}
		filtered := libraries[:0]
		for _, library := range libraries {
			if selected[library.Name] {
				filtered = append(filtered, library)
			}
		}
		libraries = filtered
	}
	lock_names := make([]string, 0, len(libraries))
	for _, library := range libraries {
		lock_names = append(lock_names, library.Name)
	}
	locks := s.acquire_library_locks(lock_names)
	for _, lock := range locks {
		lock.Lock()
	}
	defer func() {
		for _, lock := range locks {
			lock.Unlock()
		}
	}()

	// The reset runs under the same per-library locks as the scan, so no other
	// scan can re-add versions between the wipe and the rebuild.
	if force {
		ids := make([]int64, 0, len(libraries))
		for _, library := range libraries {
			ids = append(ids, library.Id)
		}
		if err := s.store.Reset_catalogs(ctx, ids); err != nil {
			return nil, fmt.Errorf("reset catalog: %w", err)
		}
	}

	return s.scan_locked(ctx, names, progress)
}

func (s *Scanner) scan_locked(ctx context.Context, names []string, progress func(Progress)) (*Result, error) {
	result := &Result{}

	libraries, err := s.store.List_libraries(ctx)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	libraries, err = filter_libraries(libraries, names)
	if err != nil {
		return nil, err
	}
	if len(libraries) == 0 {
		result.Errors = append(result.Errors, "no libraries configured")
		return result, nil
	}

	roots, lib_by_id, seen := s.scan_libraries(ctx, libraries, result, progress)

	if err := s.mark_missing(ctx, roots, lib_by_id, seen, result); err != nil {
		result.Errors = append(result.Errors, "mark missing: "+err.Error())
	}
	count, err := s.store.Count_catalog_entries(ctx, database.Catalog_filter{Libraries: names})
	if err != nil {
		result.Errors = append(result.Errors, "count entries: "+err.Error())
	} else {
		result.Entries = count
	}
	if progress != nil {
		progress(Progress{
			Phase:       "done",
			Files_found: result.Found,
			New_files:   result.New,
			Skipped:     result.Skipped,
			Errors:      len(result.Errors),
			Entries:     result.Entries,
		})
	}
	return result, nil
}

// filter_libraries narrows libraries down to the named ones. Naming no known
// library is an error, so a typo does not silently scan nothing.
func filter_libraries(libraries []database.Library, names []string) ([]database.Library, error) {
	if len(names) == 0 {
		return libraries, nil
	}
	selected := make(map[string]bool, len(names))
	for _, name := range names {
		selected[name] = true
	}
	filtered := libraries[:0]
	for _, library := range libraries {
		if selected[library.Name] {
			filtered = append(filtered, library)
		}
	}
	if len(filtered) == 0 {
		return nil, fmt.Errorf("no such library: %s", strings.Join(names, ", "))
	}
	return filtered, nil
}

// scan_libraries walks every library, discovering and processing its files,
// and returns the state mark_missing needs afterwards.
func (s *Scanner) scan_libraries(ctx context.Context, libraries []database.Library, result *Result, progress func(Progress)) ([]string, map[int64]database.Library, map[string]bool) {
	roots := make([]string, 0, len(libraries))
	lib_by_id := make(map[int64]database.Library, len(libraries))
	seen := make(map[string]bool)

	for _, library := range libraries {
		lib_by_id[library.Id] = library
		// Convert absolute-path rows left over from pre-library installs so
		// this library's relative paths resume working.
		if _, err := s.store.Normalize_library_versions(ctx, library); err != nil {
			result.Errors = append(result.Errors, library.Name+": normalize: "+err.Error())
		}

		abs, err := filepath.Abs(library.Path)
		if err != nil {
			result.Errors = append(result.Errors, err.Error())
			continue
		}
		roots = append(roots, abs)

		files, err := scanner.Discover(ctx, scanner.Discover_options{
			Root:             abs,
			Min_size_bytes:   s.opts.Min_size_bytes,
			Exclude_patterns: s.opts.Exclude_patterns,
		})
		if err != nil {
			result.Errors = append(result.Errors, err.Error())
		}
		s.group_series_files(files)
		result.Found += len(files)
		if progress != nil {
			progress(Progress{Phase: "discover", Path: library.Name, Files_found: result.Found})
		}

		for _, file := range files {
			seen[file.Path] = true
			s.process_file(ctx, library, abs, file, result, progress)
		}
	}
	return roots, lib_by_id, seen
}

// group_series_files folds plain video files that sit inside a series' show
// folder into that series, so extras and oddly named files belong to the show
// instead of becoming separate movie entries. Files whose episode pattern was
// recognized already carry their Series_root; any movie below such a folder is
// reclassified as a series member (given that folder as its root, so it groups
// by the folder title) and its version attaches directly to the show.
func (*Scanner) group_series_files(files []scanner.Found_file) {
	roots := make([]string, 0, 8)
	for _, file := range files {
		if file.Media_type == scanner.Series && file.Series_root != "" && !contains_root(roots, file.Series_root) {
			roots = append(roots, file.Series_root)
		}
	}
	if len(roots) == 0 {
		return
	}
	for i := range files {
		file := &files[i]
		if file.Media_type != scanner.Movie {
			continue
		}
		if root := covering_root(filepath.Dir(file.Path), roots); root != "" {
			file.Media_type = scanner.Series
			file.Series_root = root
		}
	}
}

func contains_root(roots []string, root string) bool {
	for _, r := range roots {
		if r == root {
			return true
		}
	}
	return false
}

// covering_root returns the first series root that contains path, or "".
func covering_root(path string, roots []string) string {
	for _, root := range roots {
		if under_any_root(path, []string{root}) {
			return root
		}
	}
	return ""
}

func (s *Scanner) process_file(ctx context.Context, library database.Library, root string, file scanner.Found_file, result *Result, progress func(Progress)) {
	mtime := format_mtime(file.Mtime)
	relative, err := filepath.Rel(root, file.Path)
	if err != nil {
		s.add_error(result, file.Path, err)
		return
	}

	if ref, found, err := s.store.Find_version_in_library(ctx, library.Id, relative); err != nil {
		s.add_error(result, file.Path, err)
	} else if found && ref.Size_bytes == file.Size_bytes && ref.Mtime == mtime {
		result.Skipped++
		s.report_file(progress, result, file.Path)
		return
	}

	result.Scanned++

	var hash string
	if computed, err := s.hash(file.Path); err == nil {
		hash = computed
	} else if !errors.Is(err, opensubtitles.Err_file_too_small) {
		s.add_error(result, file.Path, err)
	}

	info, err := s.probe(ctx, file.Path)
	if err != nil {
		s.add_error(result, file.Path, err)
		s.report_file(progress, result, file.Path)
		return
	}

	if err := s.persist(ctx, library, root, file, info, hash); err != nil {
		s.add_error(result, file.Path, err)
		s.report_file(progress, result, file.Path)
		return
	}

	result.New++
	s.report_file(progress, result, file.Path)
}

func (*Scanner) report_file(progress func(Progress), result *Result, path string) {
	if progress == nil {
		return
	}
	progress(Progress{
		Phase:         "file",
		Path:          path,
		Files_found:   result.Found,
		Files_scanned: result.Scanned,
		New_files:     result.New,
		Skipped:       result.Skipped,
		Errors:        len(result.Errors),
	})
}

// add_error records a per-file failure without aborting the scan.
func (s *Scanner) add_error(result *Result, path string, err error) {
	result.Errors = append(result.Errors, path+": "+err.Error())
	s.opts.Logger.Warn("scan: file failed", "path", path, "error", err)
}

// mark_missing removes catalogued media files under the scanned roots that were
// not seen during this scan, then drops any catalog entry left with no file.
// A file that is gone has nothing to catalogue, so its row is deleted rather
// than flagged; a title's media outside the scanned roots (another library, or
// legacy absolute-path rows) is never touched, so a partial refresh cannot
// hide files elsewhere.
func (s *Scanner) mark_missing(ctx context.Context, roots []string, lib_by_id map[int64]database.Library, seen map[string]bool, result *Result) error {
	refs, err := s.store.List_version_refs(ctx)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		path := existing_version_path(ref, lib_by_id)
		if !under_any_root(path, roots) {
			continue
		}
		if seen[path] {
			continue
		}
		if err := s.store.Delete_version(ctx, ref.Id); err != nil {
			return err
		}
		result.Missing++
	}
	_, err = s.store.Delete_orphan_entries(ctx)
	return err
}

// existing_version_path reconstructs the filesystem path of a version row.
// Library-relative rows are joined against their library's root; rows with no
// library (legacy absolute paths, or libraries outside this scan) pass through
// unchanged.
func existing_version_path(ref database.Version_ref, lib_by_id map[int64]database.Library) string {
	if ref.Library_id > 0 {
		if library, ok := lib_by_id[ref.Library_id]; ok && library.Path != "" {
			return filepath.Join(library.Path, ref.File_path)
		}
	}
	return ref.File_path
}

func under_any_root(path string, roots []string) bool {
	for _, root := range roots {
		if path == root || strings.HasPrefix(path, root+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func format_mtime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
