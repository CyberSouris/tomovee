package matcher

import (
	"testing"
)

func Test_parse_filename_recovers_year_from_date_stamp(t *testing.T) {
	cases := []struct {
		name  string
		title string
		year  int
	}{
		{"ShortTitle-SecondPart_19630512_DirectorAB.mpg", "ShortTitle-SecondPart", 1963},
		{"SeriesName&SecondStar-07 HiddenStory_20031101_CreditXY.avi", "SeriesName&SecondStar-07 HiddenStory", 2003},
		{"PlainTitle_19520524_CreditLT.avi", "PlainTitle", 1952},
		{"PlainTitle (2001).avi", "PlainTitle", 2001},
	}
	for _, c := range cases {
		got := Parse_filename(c.name)
		if got.Title != c.title || got.Year != c.year {
			t.Errorf("Parse_filename(%q) = %q (%d), want %q (%d)",
				c.name, got.Title, got.Year, c.title, c.year)
		}
	}
}

func Test_title_lookup_variants_splits_compact_credit_names(t *testing.T) {
	got := title_lookup_variants("ShortTitle-SecondPart")
	if !contains_str(got, "Short Title Second Part") {
		t.Errorf("title_lookup_variants = %v, want the CamelCase-split reading", got)
	}

	got = title_lookup_variants("SeriesName&SecondStar-07 HiddenStory")
	for _, want := range []string{"HiddenStory", "Hidden Story"} {
		if !contains_str(got, want) {
			t.Errorf("title_lookup_variants = %v, want it to contain %q", got, want)
		}
	}
}

func Test_title_lookup_variants_drops_character_prefix(t *testing.T) {
	got := title_lookup_variants("BugsBunny-SyntheticShortName")
	for _, want := range []string{"Bugs Bunny Synthetic Short Name", "Synthetic Short Name"} {
		if !contains_str(got, want) {
			t.Errorf("title_lookup_variants = %v, want it to contain %q", got, want)
		}
	}
}

func Test_input_hints_include_split_and_trailing_readings(t *testing.T) {
	hints := input_hints(Input{
		File_name: "SeriesName&SecondStar-07 HiddenStory_20031101_CreditXY.avi",
	})
	found_year := false
	for _, h := range hints {
		if h.Year == 2003 {
			found_year = true
		}
		if h.Title == "Hidden Story" && h.Year == 2003 {
			return
		}
	}
	if !found_year {
		t.Errorf("hints = %+v, want the date-stamp year 2003", hints)
	}
	t.Errorf("hints = %+v, want a %q reading with year 2003", hints, "Hidden Story")
}
