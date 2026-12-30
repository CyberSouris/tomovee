package matching_test

import (
	"context"
	"testing"

	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

type synthetic_offline_hit struct {
	imdb_id string
	title   string
	year    int
}

func (f synthetic_offline_hit) Search(context.Context, string, int, scanner.Media_type) ([]matcher.Offline_candidate, error) {
	return []matcher.Offline_candidate{{
		Imdb_id: f.imdb_id, Title: f.title, Year: f.year,
		Media_type: scanner.Movie, Matched_title: f.title,
	}}, nil
}

func Test_run_merges_duplicate_external_id(t *testing.T) {
	ctx := context.Background()
	service, store := new_offline_service(t, synthetic_offline_hit{
		imdb_id: "tt0000420", title: "Synthetic Duplicate", year: 1977,
	})
	first, err := store.Upsert_catalog_entry(ctx, database.Catalog_entry{
		Media_type: "movie", Title: "Synthetic Duplicate", Release_year: 1977,
		Imdb_id: "tt0000420",
	})
	must_no_err(t, err, "insert first entry")
	_, err = store.Save_version(ctx, database.Version{
		File_path: "/media/Synthetic.Duplicate.1977.mkv", Catalog_entry_id: first,
		Size_bytes: 1000, Status: "matched",
	})
	must_no_err(t, err, "save first version")

	second, err := store.Upsert_catalog_entry(ctx, database.Catalog_entry{
		Media_type: "movie", Title: "Synthetic Duplicate Alt", Release_year: 1977,
	})
	must_no_err(t, err, "insert second entry")
	_, err = store.Save_version(ctx, database.Version{
		File_path: "/media/Synthetic.Duplicate.Alt.mkv", Catalog_entry_id: second,
		Size_bytes: 900,
	})
	must_no_err(t, err, "save second version")

	result, err := service.Run(ctx, nil, nil)
	must_no_err(t, err, "run")
	if result.Total != 1 || result.Matched != 1 || len(result.Errors) != 0 {
		t.Fatalf("result = %+v", result)
	}
	versions, err := store.List_versions_for_entry(ctx, first)
	must_no_err(t, err, "list versions")
	if len(versions) != 2 {
		t.Errorf("versions on surviving entry = %d, want 2", len(versions))
	}
	entries, err := store.List_catalog_entries(ctx, database.Catalog_filter{})
	must_no_err(t, err, "list entries")
	if len(entries) != 1 || entries[0].Id != first {
		t.Errorf("entries = %+v, want only the surviving entry %d", entries, first)
	}
}
