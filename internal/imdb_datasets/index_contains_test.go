package imdb_datasets

import (
	"context"
	"strings"
	"testing"
)

func Test_Search_contains(t *testing.T) {
	index := New_index([]Title{
		{Id: "tt0000001", Title_type: "movie", Primary_title: "Asterix in Britain", Original_title: "Asterix in Britain", Start_year: 1986},
		{Id: "tt0000002", Title_type: "movie", Primary_title: "Asterix vs Caesar", Original_title: "Asterix vs Caesar", Start_year: 1985},
		{Id: "tt0000003", Title_type: "movie", Primary_title: "Zootropolis", Original_title: "Zootropolis", Start_year: 2016},
		{Id: "tt0000004", Title_type: "movie", Primary_title: "The Addams Family", Original_title: "The Addams Family", Start_year: 1991},
	})
	akas, err := Parse_akas(strings.NewReader(
		"titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n" +
			"tt0000001\t1\tAsterix a Kleopatra\tCZ\tcs\ttranslated\t\t0\n"))
	if err != nil {
		t.Fatalf("parse akas: %v", err)
	}
	index.Index_akas(akas)

	got := index.Search_contains(context.Background(), "Asterix")
	ids := map[string]bool{}
	for _, result := range got {
		ids[result.Id] = true
	}
	if len(got) != 3 || !ids["tt0000001"] || !ids["tt0000002"] {
		t.Errorf("search for Asterix = %+v, want the two Asterix titles plus the aka", got)
	}
	found_aka := false
	for _, result := range got {
		if result.Matched_title == "Asterix a Kleopatra" {
			found_aka = true
		}
	}
	if !found_aka {
		t.Errorf("search for Asterix = %+v, want the aka match", got)
	}

	got = index.Search_contains(context.Background(), "Asterix in Britain")
	if len(got) != 1 || got[0].Id != "tt0000001" || got[0].Matched_title != "Asterix in Britain" {
		t.Errorf("search for Asterix in Britain = %+v, want the one exact title", got)
	}

	got = index.Search_contains(context.Background(), "Zootropolis")
	if len(got) != 1 || got[0].Id != "tt0000003" || got[0].Matched_title != "Zootropolis" {
		t.Errorf("search for Zootropolis = %+v, want the Zootropolis title", got)
	}

	got = index.Search_contains(context.Background(), "Asterix a Kleopatra")
	if len(got) != 1 || got[0].Matched_title != "Asterix a Kleopatra" {
		t.Errorf("search for the aka = %+v, want the aka match", got)
	}

	got = index.Search_contains(context.Background(), "The Addams Family")
	if len(got) != 1 || got[0].Id != "tt0000004" {
		t.Errorf("search for The Addams Family = %+v, want the one title", got)
	}
}
