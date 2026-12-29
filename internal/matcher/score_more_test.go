package matcher

import "testing"

func Test_score_match_decades_apart_are_not_confident(t *testing.T) {
	exact_title := "Synthetic Sequel"
	got := score_match(exact_title, 2005, exact_title, 2028)
	if got >= default_min_confidence {
		t.Errorf("score_match for a 23-year gap = %v, want below %v", got, default_min_confidence)
	}
	near := score_match(exact_title, 2005, exact_title, 2012)
	if near < 0.6 {
		t.Errorf("score_match for a 7-year gap = %v, want at least 0.6", near)
	}
}
