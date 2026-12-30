package matcher

import (
	"testing"
)

func contains_str(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func Test_title_lookup_variants_drops_release_decoration(t *testing.T) {
	cases := map[string]string{
		"LADY-A-TRAMP-1-cz":                              "LADY A TRAMP",
		"Asterix 1 - Asterix a Galové":                   "Asterix a Galové",
		"Jak-vycvicit-draka-1":                           "Jak vycvicit draka",
		"Zootropolis.2016.BRRip.x264.AC3.CZ.SK-microbes": "Zootropolis",
		"Zakletá jeskyně fantasy pohádka SK ČR":          "Zakletá jeskyně",
	}
	for in, want := range cases {
		got := title_lookup_variants(in)
		if !contains_str(got, want) {
			t.Errorf("title_lookup_variants(%q) = %v, want it to contain %q", in, got, want)
		}
	}
}

func Test_title_lookup_variants_splits_localized_movie_phrase(t *testing.T) {
	got := title_lookup_variants("Synthetic Hero ve filmu The Synthetic Hero Movie")
	for _, want := range []string{"Synthetic Hero", "The Synthetic Hero Movie"} {
		if !contains_str(got, want) {
			t.Errorf("title_lookup_variants = %v, want it to contain %q", got, want)
		}
	}
	if got[0] != "Synthetic Hero ve filmu The Synthetic Hero Movie" {
		t.Errorf("first variant = %q, want the original title first", got[0])
	}
}

func Test_title_lookup_variants_keeps_original_first(t *testing.T) {
	got := title_lookup_variants("Spider-Man")
	if len(got) == 0 || got[0] != "Spider-Man" {
		t.Errorf("first variant = %v, want the original title first", got)
	}
}

func Test_is_numeric_title(t *testing.T) {
	for _, in := range []string{"01", "1 900", "10", "  12  "} {
		if !is_numeric_title(in) {
			t.Errorf("is_numeric_title(%q) = false, want true", in)
		}
	}
	for _, in := range []string{"Asterix", "10½", "The Matrix", "1-900"} {
		if is_numeric_title(in) {
			t.Errorf("is_numeric_title(%q) = true, want false", in)
		}
	}
}

func Test_input_hints_skips_numeric_titles_without_year(t *testing.T) {
	hints := input_hints(Input{File_name: "01.avi"})
	if len(hints) != 1 || hints[0].Title != "" {
		t.Errorf("hints = %+v, want a single empty-title hint", hints)
	}
	hints = input_hints(Input{File_name: "LADY-A-TRAMP-1-cz.avi"})
	found := false
	for _, h := range hints {
		if h.Title == "LADY A TRAMP" {
			found = true
		}
	}
	if !found {
		t.Errorf("hints = %+v, want a LADY A Tramp reading", hints)
	}
	foundNumber := false
	for _, h := range hints {
		if h.Title == "LADY A TRAMP 1" {
			foundNumber = true
		}
	}
	if !foundNumber {
		t.Errorf("hints = %+v, want the number variant too", hints)
	}
}
