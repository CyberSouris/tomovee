package library_search

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/imdb_datasets"
)

func must_no_err(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// test_fixture wires a real main database, a separate cache file, and an
// optional IMDb datasets index so the tests cover the same wiring as cmd_serve.
func test_fixture(t *testing.T) (*Index, *database.Store, string) {
	t.Helper()
	db, err := database.Open(":memory:")
	must_no_err(t, err, "open main database")
	t.Cleanup(func() { _ = db.Close() })
	store := database.New_store(db)
	cache_path := filepath.Join(t.TempDir(), "subdir", "library-search.db")
	idx := Open(cache_path, store, nil)
	t.Cleanup(func() { _ = idx.Close() })
	return idx, store, cache_path
}

func add_entry(ctx context.Context, t *testing.T, store *database.Store, title, imdb_id string) int64 {
	t.Helper()
	id, err := store.Upsert_catalog_entry(ctx, database.Catalog_entry{
		Media_type: "movie", Title: title, Release_year: 1999, Imdb_id: imdb_id,
	})
	must_no_err(t, err, "upsert entry")
	return id
}

func add_file(ctx context.Context, t *testing.T, store *database.Store, entry_id int64, path string) {
	t.Helper()
	_, err := store.Save_version(ctx, database.Version{
		Catalog_entry_id: entry_id, File_path: path, Size_bytes: 1, Status: "needs_lookup",
	})
	must_no_err(t, err, "save version")
}

func kinds(suggestions []Suggestion) []string {
	out := make([]string, 0, len(suggestions))
	for _, s := range suggestions {
		out = append(out, s.Kind)
	}
	return out
}

func Test_autocomplete_indexes_filenames_titles_and_akas(t *testing.T) {
	ctx := context.Background()
	idx, store, _ := test_fixture(t)

	matrix := add_entry(ctx, t, store, "The Matrix", "tt0133093")
	add_file(ctx, t, store, matrix, "movies/The Matrix (1999)/The.Matrix.1999.1080p.mkv")
	must_no_err(t, store.Set_entry_files_status(ctx, matrix, "matched"), "mark matched")

	unknown := add_entry(ctx, t, store, "Unknown Film", "")
	add_file(ctx, t, store, unknown, "movies/Unknown.Film.2020.mkv")
	add_file(ctx, t, store, 0, "movies/Orphan.Clip.mkv")

	datasets := imdb_datasets.New_index([]imdb_datasets.Title{
		{Id: "tt0133093", Title_type: "movie", Primary_title: "The Matrix", Start_year: 1999},
	})
	datasets.Index_akas([]imdb_datasets.Akas{
		{Id: "tt0133093", Title: "The Matrix", Is_original: true},
		{Id: "tt0133093", Title: "Matrix"},
		{Id: "tt0133093", Title: "La Matrice"},
	})
	idx.Set_datasets(datasets)

	// "mat" matches the matched title, the aka, and both matrix filenames, but
	// the single entry for The Matrix is returned once (title outranks aka/file).
	hits, err := idx.Autocomplete(ctx, "mat", 8)
	must_no_err(t, err, "autocomplete mat")
	var matrix_hits int
	for _, hit := range hits {
		if hit.Catalog_entry_id == matrix {
			matrix_hits++
			if hit.Kind != "title" || hit.Title != "The Matrix" || hit.Release_year != 1999 || hit.Media_type != "movie" {
				t.Errorf("unexpected matrix hit: %+v", hit)
			}
		}
	}
	if matrix_hits != 1 {
		t.Errorf("got %d hits for matrix entry, want 1: %+v", matrix_hits, hits)
	}

	// An aka-only query returns the aka string as Match while keeping the
	// catalog title as the label to display.
	aka_hits, err := idx.Autocomplete(ctx, "la mat", 8)
	must_no_err(t, err, "autocomplete aka")
	if len(aka_hits) != 1 || aka_hits[0].Kind != "aka" || aka_hits[0].Title != "The Matrix" || aka_hits[0].Match != "La Matrice" {
		t.Errorf("aka autocomplete = %+v, want one aka hit for The Matrix", aka_hits)
	}

	// A detached file still autocompletes by filename, with no catalog entry.
	orphan_hits, err := idx.Autocomplete(ctx, "orphan", 8)
	must_no_err(t, err, "autocomplete orphan")
	if len(orphan_hits) != 1 || orphan_hits[0].Catalog_entry_id != 0 || orphan_hits[0].Match != "Orphan.Clip.mkv" {
		t.Errorf("orphan autocomplete = %+v, want one detached filename hit", orphan_hits)
	}
}

func Test_sync_tracks_store_changes_and_persists_cache(t *testing.T) {
	ctx := context.Background()
	idx, store, cache_path := test_fixture(t)

	hits, err := idx.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "empty autocomplete")
	if len(hits) != 0 {
		t.Fatalf("expected no hits before indexing, got %+v", hits)
	}

	entry := add_entry(ctx, t, store, "Arrival", "")
	add_file(ctx, t, store, entry, "movies/Arrival.2016.mkv")
	must_no_err(t, store.Set_entry_files_status(ctx, entry, "matched"), "mark matched")

	hits, err = idx.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "autocomplete after writes")
	if len(hits) == 0 || hits[0].Catalog_entry_id != entry || hits[0].Kind != "title" {
		t.Fatalf("expected a title hit after the store changed, got %+v", hits)
	}
	if got := kinds(hits); got[0] != "title" {
		t.Errorf("first hit kind = %q, want title", got[0])
	}

	// Reopening the cache file (a fresh process) still answers from the cache
	// without another main-database write.
	reopened := Open(cache_path, store, nil)
	defer reopened.Close()
	again, err := reopened.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "autocomplete after reopen")
	if len(again) != len(hits) {
		t.Errorf("autocomplete after reopen = %+v, want %+v", again, hits)
	}
}

func Test_cache_created_lazily(t *testing.T) {
	ctx := context.Background()
	idx, store, cache_path := test_fixture(t)
	if _, err := os.Stat(cache_path); !os.IsNotExist(err) {
		t.Fatalf("cache file should not exist before first use, stat err: %v", err)
	}
	entry := add_entry(ctx, t, store, "Arrival", "")
	add_file(ctx, t, store, entry, "movies/Arrival.2016.mkv")
	must_no_err(t, store.Set_entry_files_status(ctx, entry, "matched"), "mark matched")

	hits, err := idx.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "autocomplete")
	if len(hits) == 0 || hits[0].Catalog_entry_id != entry {
		t.Fatalf("autocomplete = %+v, want a hit for entry %d", hits, entry)
	}
	if _, err := os.Stat(cache_path); err != nil {
		t.Fatalf("cache file was not created on first use: %v", err)
	}
}

func Test_stale_schema_version_wipes_cache(t *testing.T) {
	ctx := context.Background()
	idx, store, cache_path := test_fixture(t)
	entry := add_entry(ctx, t, store, "Arrival", "")
	add_file(ctx, t, store, entry, "movies/Arrival.2016.mkv")
	must_no_err(t, store.Set_entry_files_status(ctx, entry, "matched"), "mark matched")
	hits, err := idx.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "initial autocomplete")
	if len(hits) == 0 {
		t.Fatal("expected initial hit")
	}
	must_no_err(t, idx.Close(), "close cache")

	// Simulate a cache written by an older schema: lower version and no rows.
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(cache_path))
	must_no_err(t, err, "open cache file")
	_, err = db.Exec("PRAGMA user_version = 0")
	must_no_err(t, err, "lower user_version")
	_, err = db.Exec("DELETE FROM library_fts")
	must_no_err(t, err, "clear stale rows")
	must_no_err(t, db.Close(), "close cache file")

	reopened := Open(cache_path, store, nil)
	defer reopened.Close()
	hits, err = reopened.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "autocomplete after schema wipe")
	if len(hits) == 0 || hits[0].Kind != "title" || hits[0].Catalog_entry_id != entry {
		t.Fatalf("autocomplete after schema wipe = %+v, want rebuilt title hit", hits)
	}
}

func Test_corrupt_cache_is_recreated(t *testing.T) {
	ctx := context.Background()
	_, store, cache_path := test_fixture(t)
	must_no_err(t, os.MkdirAll(filepath.Dir(cache_path), 0o750), "create cache dir")
	must_no_err(t, os.WriteFile(cache_path, []byte("not a sqlite database"), 0o600), "corrupt cache")

	idx := Open(cache_path, store, nil)
	defer idx.Close()
	entry := add_entry(ctx, t, store, "Arrival", "")
	add_file(ctx, t, store, entry, "movies/Arrival.2016.mkv")
	must_no_err(t, store.Set_entry_files_status(ctx, entry, "matched"), "mark matched")

	hits, err := idx.Autocomplete(ctx, "arrival", 8)
	must_no_err(t, err, "autocomplete with corrupt cache")
	if len(hits) == 0 || hits[0].Catalog_entry_id != entry {
		t.Fatalf("autocomplete = %+v, want rebuilt hit for entry %d", hits, entry)
	}
}

func Test_fts_query(t *testing.T) {
	if got := fts_query("  The_Matrix (1999)! "); got != `"the"* "matrix"* "1999"*` {
		t.Errorf("fts_query = %q", got)
	}
	if got := fts_query("..."); got != "" {
		t.Errorf("fts_query on punctuation = %q, want empty", got)
	}
}
