// Package library_search maintains a rebuildable FTS5 index over the user's
// own library: stored filenames, matched titles, and the IMDb alternative
// titles of matched entries. It lives in a separate cache database (under the
// XDG cache directory) so the main database stays purely relational. Every row
// can be reconstructed from the main database, so the cache is created lazily
// in the background and wiped whenever its schema changes.
package library_search

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/cybersouris/tomovee/internal/config"
	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/imdb_datasets"

	_ "modernc.org/sqlite"
)

// Default_db_path returns the cache file holding the library FTS index.
func Default_db_path() string {
	return filepath.Join(config.Default_cache_dir(), "library-search.db")
}

// cache_schema_version is stored in the cache database's user_version pragma.
// Bump it whenever create_schema_sql changes: Open then wipes the FTS table and
// lets Sync rebuild everything from the main database.
const cache_schema_version = 1

const create_schema_sql = `
CREATE VIRTUAL TABLE IF NOT EXISTS library_fts USING fts5(
	text,
	kind UNINDEXED,
	catalog_entry_id UNINDEXED,
	display_title UNINDEXED,
	file_name UNINDEXED,
	release_year UNINDEXED,
	media_type UNINDEXED,
	file_path UNINDEXED,
	tokenize = 'unicode61 remove_diacritics 2'
)`

// Suggestion is one autocomplete hit from the library index. A hit with a
// Catalog_entry_id opens that title's detail page; a detached filename hit has
// no entry and leads to the unmatched list instead.
type Suggestion struct {
	Catalog_entry_id int64  `json:"catalog_entry_id,omitempty"`
	Title            string `json:"title"`
	Release_year     int    `json:"release_year,omitempty"`
	Media_type       string `json:"media_type,omitempty"`
	Match            string `json:"match"`
	Kind             string `json:"kind"` // "title" | "aka" | "filename"
	File_path        string `json:"file_path,omitempty"`
}

// Index owns the cache database and keeps it in sync with the main store.
type Index struct {
	db_path  string
	store    *database.Store
	logger   *slog.Logger
	datasets atomic.Pointer[imdb_datasets.Index]
	// ds_gen changes whenever a new datasets index is attached, so Sync can
	// rebuild the aka rows even when the main store itself did not change.
	ds_gen    atomic.Uint64
	mu        sync.Mutex
	db        *sql.DB
	synced    uint64
	synced_ds uint64
}

// Open returns a handle to the cache database at db_path without creating it
// yet. The file is created (or wiped and recreated) on first use, normally by
// the background Sync started at daemon startup.
func Open(db_path string, store *database.Store, logger *slog.Logger) *Index {
	if logger == nil {
		logger = slog.Default()
	}
	return &Index{db_path: db_path, store: store, logger: logger}
}

// Close releases the cache database handle once any in-flight build or query
// has finished.
func (idx *Index) Close() error {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.db == nil {
		return nil
	}
	err := idx.db.Close()
	idx.db = nil
	return err
}

// Set_datasets attaches the offline IMDb index used to look up aka titles for
// matched entries. It is safe to call while autocomplete requests are served.
func (idx *Index) Set_datasets(datasets *imdb_datasets.Index) {
	idx.datasets.Store(datasets)
	idx.ds_gen.Add(1)
}

// Sync creates the cache database if needed and rebuilds its FTS contents when
// the main store or the datasets index has changed since the last rebuild.
func (idx *Index) Sync(ctx context.Context) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.sync_locked(ctx)
}

func (idx *Index) sync_locked(ctx context.Context) error {
	if idx.store == nil {
		return nil
	}
	if err := idx.ensure_db(); err != nil {
		return err
	}
	change := idx.store.Change_count()
	ds_gen := idx.ds_gen.Load()
	if change == idx.synced && ds_gen == idx.synced_ds {
		return nil
	}
	if err := idx.rebuild(ctx); err != nil {
		return err
	}
	idx.synced = change
	idx.synced_ds = ds_gen
	return nil
}

// ensure_db opens the cache file, creating or wiping it when it is absent or
// carries an incompatible schema. A corrupted file is deleted and recreated
// once, since its contents are always disposable.
func (idx *Index) ensure_db() error {
	if idx.db != nil {
		return nil
	}
	db, err := open_cache_db(idx.db_path)
	if err == nil {
		idx.db = db
		return nil
	}
	idx.logger.Warn("library search cache unusable, recreating", "path", idx.db_path, "error", err)
	wipe_cache_file(idx.db_path)
	db, err = open_cache_db(idx.db_path)
	if err != nil {
		return err
	}
	idx.db = db
	return nil
}

func open_cache_db(db_path string) (*sql.DB, error) {
	if dir := filepath.Dir(db_path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create library search cache directory: %w", err)
		}
	}
	dsn := "file:" + url.PathEscape(db_path) + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open library search cache: %w", err)
	}
	// Serializing writes and reads on one connection keeps an in-memory cache
	// database (:memory:) consistent between Sync and Autocomplete.
	db.SetMaxOpenConns(1)
	if err := init_cache_schema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize library search cache: %w", err)
	}
	return db, nil
}

func init_cache_schema(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != cache_schema_version {
		if _, err := db.Exec("DROP TABLE IF EXISTS library_fts"); err != nil {
			return err
		}
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", cache_schema_version)); err != nil {
			return err
		}
	}
	_, err := db.Exec(create_schema_sql)
	return err
}

func wipe_cache_file(db_path string) {
	_ = os.Remove(db_path)
	_ = os.Remove(db_path + "-wal")
	_ = os.Remove(db_path + "-shm")
}

// rebuild replaces the FTS table from a fresh read of the main database. The
// cache database is derived data, so a full rebuild is simpler and safer than
// trying to mirror every write path incrementally.
func (idx *Index) rebuild(ctx context.Context) error {
	return database.Retry_busy(ctx, func() error {
		tx, err := idx.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "DELETE FROM library_fts"); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO library_fts
				(text, kind, catalog_entry_id, display_title, file_name, release_year, media_type, file_path)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		insert := func(text, kind string, entry_id int64, title, name string, year int, media_type, path string) error {
			_, err := stmt.ExecContext(ctx, text, kind, entry_id, title, name, year, media_type, path)
			return err
		}
		if err := idx.index_files(ctx, insert); err != nil {
			return err
		}
		if err := idx.index_matched_entries(ctx, insert); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// index_files adds one searchable row per stored media file, using slashes as
// token separators so both folder names and the basename can be searched.
func (idx *Index) index_files(ctx context.Context, insert insert_row) error {
	rows, err := database.Retry_on_busy(ctx, func() (*sql.Rows, error) {
		return idx.store.Sql().QueryContext(ctx, `
			SELECT mf.file_path,
			       COALESCE(mf.catalog_entry_id, ep.catalog_entry_id, 0) AS entry_id,
			       COALESCE(ce.title, '') AS title
			FROM media_file mf
			LEFT JOIN episode ep ON ep.id = mf.episode_id
			LEFT JOIN catalog_entry ce ON ce.id = COALESCE(mf.catalog_entry_id, ep.catalog_entry_id)`)
	})
	if err != nil {
		return err
	}
	defer rows.Close()
	slash := strings.NewReplacer("/", " ", "\\", " ")
	for rows.Next() {
		var path, title string
		var entry_id int64
		if err := rows.Scan(&path, &entry_id, &title); err != nil {
			return err
		}
		name := filepath.Base(path)
		if err := insert(slash.Replace(path), "filename", entry_id, title, name, 0, "", path); err != nil {
			return err
		}
	}
	return rows.Err()
}

// index_matched_entries adds the matched title and its IMDb aka titles for
// every entry that owns at least one matched file.
func (idx *Index) index_matched_entries(ctx context.Context, insert insert_row) error {
	rows, err := database.Retry_on_busy(ctx, func() (*sql.Rows, error) {
		return idx.store.Sql().QueryContext(ctx, `
			SELECT ce.id, ce.title, COALESCE(ce.release_year, 0), ce.media_type, COALESCE(ce.imdb_id, '')
			FROM catalog_entry ce
			WHERE EXISTS (
				SELECT 1 FROM media_file mf
				WHERE mf.status = 1
				  AND (mf.catalog_entry_id = ce.id
				       OR mf.episode_id IN (SELECT id FROM episode WHERE catalog_entry_id = ce.id)))`)
	})
	if err != nil {
		return err
	}
	defer rows.Close()
	datasets := idx.datasets.Load()
	for rows.Next() {
		var id int64
		var title, imdb_id string
		var year, media_code int
		if err := rows.Scan(&id, &title, &year, &media_code, &imdb_id); err != nil {
			return err
		}
		if title == "" {
			continue
		}
		media_type := database.Media_type_name(media_code)
		if err := insert(title, "title", id, title, "", year, media_type, ""); err != nil {
			return err
		}
		if datasets == nil || imdb_id == "" {
			continue
		}
		if err := index_akas(ctx, datasets, insert, id, title, imdb_id, year, media_type); err != nil {
			return err
		}
	}
	return rows.Err()
}

// index_akas adds the alternative titles of one matched entry, skipping variants
// that only repeat the primary title.
func index_akas(ctx context.Context, datasets *imdb_datasets.Index, insert insert_row, id int64, title, imdb_id string, year int, media_type string) error {
	seen := map[string]bool{strings.ToLower(title): true}
	for _, aka := range datasets.Akas_for_id(ctx, imdb_id) {
		key := strings.ToLower(strings.TrimSpace(aka))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if err := insert(aka, "aka", id, title, "", year, media_type, ""); err != nil {
			return err
		}
	}
	return nil
}

type insert_row func(text, kind string, entry_id int64, title, name string, year int, media_type, path string) error

// max_suggestions, max_candidates and max_query_tokens keep autocomplete
// responses small even for popular prefixes that hit thousands of filenames.
const (
	max_suggestions  = 8
	max_candidates   = 200
	max_query_tokens = 8
)

// Autocomplete returns the best library suggestions for a prefix of the query.
// Titles rank above alternative titles, which rank above filenames; at most one
// suggestion is returned per catalog entry.
func (idx *Index) Autocomplete(ctx context.Context, query string, limit int) ([]Suggestion, error) {
	if limit <= 0 {
		limit = max_suggestions
	}
	if limit > 20 {
		limit = 20
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if err := idx.sync_locked(ctx); err != nil {
		return nil, err
	}
	match := fts_query(query)
	if match == "" {
		return nil, nil
	}
	rows, err := database.Retry_on_busy(ctx, func() (*sql.Rows, error) {
		return idx.db.QueryContext(ctx, `
			SELECT kind, catalog_entry_id, display_title, file_name, release_year, media_type, file_path, text
			FROM library_fts
			WHERE library_fts MATCH ?
			ORDER BY CASE kind WHEN 'title' THEN 0 WHEN 'aka' THEN 1 ELSE 2 END,
			         bm25(library_fts), catalog_entry_id
			LIMIT ?`, match, max_candidates)
	})
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collect_suggestions(rows, limit)
}

func collect_suggestions(rows *sql.Rows, limit int) ([]Suggestion, error) {
	seen_entry := make(map[int64]bool)
	seen_detached := make(map[string]bool)
	var out []Suggestion
	for rows.Next() {
		var kind, title, name, media_type, path, text string
		var entry_id int64
		var year int
		if err := rows.Scan(&kind, &entry_id, &title, &name, &year, &media_type, &path, &text); err != nil {
			return out, err
		}
		if entry_id > 0 {
			if seen_entry[entry_id] {
				continue
			}
			seen_entry[entry_id] = true
		} else {
			if seen_detached[path] {
				continue
			}
			seen_detached[path] = true
		}
		if title == "" {
			title = name
		}
		match_text := text
		if kind == "filename" {
			match_text = name
		}
		out = append(out, Suggestion{
			Catalog_entry_id: entry_id,
			Title:            title,
			Release_year:     year,
			Media_type:       media_type,
			Match:            match_text,
			Kind:             kind,
			File_path:        path,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

// fts_query turns user input into an AND of FTS5 prefix terms, so "the mat"
// matches "The Matrix" while punctuation and path separators are ignored.
func fts_query(query string) string {
	var terms []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 && len(terms) < max_query_tokens {
			terms = append(terms, `"`+strings.ToLower(string(cur))+`"*`)
		}
		cur = nil
	}
	for _, r := range strings.ToLower(query) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(terms, " ")
}
