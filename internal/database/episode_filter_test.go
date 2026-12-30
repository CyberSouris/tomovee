package database

import (
	"context"
	"testing"
)

// A series whose files all belong to episodes has no direct catalog_entry_id on
// its media_file rows, so library, language, and resolution filters must look
// through the entry's episodes just like the status filter already does.
func Test_list_catalog_entries_episode_owned_file_filters(t *testing.T) {
	ctx := context.Background()
	store := new_test_store(t)
	must_no_err(t, store.Upsert_library(ctx, "Kids", "/media/kids", false), "upsert library")
	libraries, err := store.List_libraries(ctx)
	must_no_err(t, err, "list libraries")
	lib_id := libraries[0].Id

	entry_id, err := store.Upsert_catalog_entry(ctx, Catalog_entry{
		Media_type: "series", Title: "Synthetic Episode Show",
	})
	must_no_err(t, err, "upsert entry")
	episode_id, err := store.Upsert_episode(ctx, Episode{
		Catalog_entry_id: entry_id, Season_number: 1, Episode_number: 1,
	})
	must_no_err(t, err, "upsert episode")
	_, err = store.Save_version(ctx, Version{
		Episode_id: episode_id, Library_id: lib_id,
		File_path: "Synthetic.Episode.Show.S01E01.mkv", Size_bytes: 1,
		Resolution_height: 1080, Status: "needs_lookup",
		Audio: []Audio_track{{Language: "eng"}},
	})
	must_no_err(t, err, "save episode version")

	for name, filter := range map[string]Catalog_filter{
		"library":    {Library: "Kids"},
		"libraries":  {Libraries: []string{"Kids"}},
		"resolution": {Resolution: "1080p"},
		"language":   {Language: "eng"},
		"status":     {Status: "needs_lookup"},
	} {
		got := list_titles(ctx, t, store, filter)
		if len(got) != 1 || got[0] != "Synthetic Episode Show" {
			t.Errorf("%s filter = %v, want [Synthetic Episode Show]", name, got)
		}
	}
	if got := list_titles(ctx, t, store, Catalog_filter{Libraries: []string{"Other"}}); len(got) != 0 {
		t.Errorf("other library filter = %v, want none", got)
	}
}
