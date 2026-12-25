package webserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/library_search"
)

func Test_library_search_endpoint(t *testing.T) {
	server, store := new_test_server(t)
	ctx := context.Background()

	rec := do_request(t, server, "GET", "/api/v1/library-search", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty q status = %d, want 400", rec.Code)
	}

	type response struct {
		Suggestions []library_search.Suggestion `json:"suggestions"`
	}
	rec = do_request(t, server, "GET", "/api/v1/library-search?q=matrix", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("nil index status = %d, want 200", rec.Code)
	}
	if got := decode[response](t, rec); len(got.Suggestions) != 0 {
		t.Fatalf("nil index suggestions = %+v, want empty", got.Suggestions)
	}

	idx := library_search.Open(":memory:", store, nil)
	defer idx.Close()
	server.library_search = idx

	entry_id, err := store.Upsert_catalog_entry(ctx, database.Catalog_entry{
		Media_type: "movie", Title: "The Matrix", Release_year: 1999, Imdb_id: "tt0133093",
	})
	must_no_err(t, err, "upsert entry")
	_, err = store.Save_version(ctx, database.Version{
		Catalog_entry_id: entry_id, File_path: "movies/The.Matrix.1999.mkv", Size_bytes: 1,
	})
	must_no_err(t, err, "save version")
	must_no_err(t, store.Set_entry_files_status(ctx, entry_id, "matched"), "mark matched")

	rec = do_request(t, server, "GET", "/api/v1/library-search?q=mat&limit=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("autocomplete status = %d, want 200", rec.Code)
	}
	got := decode[response](t, rec)
	if len(got.Suggestions) != 1 || got.Suggestions[0].Catalog_entry_id != entry_id || got.Suggestions[0].Kind != "title" {
		t.Errorf("suggestions = %+v, want one title hit for entry %d", got.Suggestions, entry_id)
	}
}
