package webserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybersouris/tomovee/internal/imdb_datasets"
	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/scanner"
)

// debug_offline is a canned Offline_source that answers only movie lookups.
type debug_offline struct{}

func (debug_offline) Search(_ context.Context, _ string, _ int, kind scanner.Media_type) ([]matcher.Offline_candidate, error) {
	if kind != scanner.Movie {
		return nil, nil
	}
	return []matcher.Offline_candidate{{
		Imdb_id: "tt0133093", Title: "The Matrix", Year: 1999,
		Media_type: scanner.Movie, Matched_title: "The Matrix",
	}}, nil
}

func Test_Debug_imdb_search_disabled(t *testing.T) {
	server, _ := new_test_server(t)
	recorder := do_request(t, server, "GET", "/api/v1/debug/imdb/search?q=Matrix", "")
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	payload := decode[map[string]string](t, recorder)
	if payload["error"] == "" {
		t.Fatal("expected an error message")
	}
}

func Test_Debug_imdb_search_requires_query(t *testing.T) {
	server, _ := new_test_server_with_offline(t, debug_offline{})
	if recorder := do_request(t, server, "PUT", "/api/v1/settings", `{"debug_imdb_search":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("enable debug api: status = %d", recorder.Code)
	}
	recorder := do_request(t, server, "GET", "/api/v1/debug/imdb/search", "")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

func Test_Debug_imdb_search_enabled(t *testing.T) {
	server, _ := new_test_server_with_offline(t, debug_offline{})
	if recorder := do_request(t, server, "PUT", "/api/v1/settings", `{"debug_imdb_search":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("enable debug api: status = %d", recorder.Code)
	}
	recorder := do_request(t, server, "GET", "/api/v1/debug/imdb/search?q=Matrix", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	response := decode[debug_imdb_search_response](t, recorder)
	if response.Query != "Matrix" {
		t.Errorf("query = %q, want %q", response.Query, "Matrix")
	}
	if len(response.Results) != 1 {
		t.Fatalf("results = %+v, want one hit", response.Results)
	}
	hit := response.Results[0]
	if hit.Imdb_id != "tt0133093" || hit.Title != "The Matrix" || hit.Media_type != "movie" {
		t.Errorf("unexpected hit: %+v", hit)
	}
}

func Test_Debug_imdb_search_type_filter(t *testing.T) {
	server, _ := new_test_server_with_offline(t, debug_offline{})
	if recorder := do_request(t, server, "PUT", "/api/v1/settings", `{"debug_imdb_search":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("enable debug api: status = %d", recorder.Code)
	}
	recorder := do_request(t, server, "GET", "/api/v1/debug/imdb/search?q=Matrix&type=series", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	response := decode[debug_imdb_search_response](t, recorder)
	if len(response.Results) != 0 {
		t.Errorf("series search returned %+v, want none", response.Results)
	}
}

func Test_Debug_media_types(t *testing.T) {
	tests := []struct {
		raw  string
		want []scanner.Media_type
	}{
		{"", []scanner.Media_type{scanner.Movie, scanner.Series}},
		{"movie", []scanner.Media_type{scanner.Movie}},
		{"series", []scanner.Media_type{scanner.Series}},
	}
	for _, test := range tests {
		got := debug_media_types(test.raw)
		if len(got) != len(test.want) {
			t.Errorf("debug_media_types(%q) = %v, want %v", test.raw, got, test.want)
			continue
		}
		for i := range got {
			if got[i] != test.want[i] {
				t.Errorf("debug_media_types(%q)[%d] = %v, want %v", test.raw, i, got[i], test.want[i])
			}
		}
	}
}

func Test_Debug_imdb_search_with_real_index(t *testing.T) {
	titles, err := imdb_datasets.Parse_titles(strings.NewReader(
		"tconst\ttitleType\tprimaryTitle\toriginalTitle\tisAdult\tstartYear\tendYear\truntimeMinutes\tgenres\n" +
			"tt0000001\tmovie\tAsterix a Kleopatra\tAsterix a Kleopatra\t0\t1968\t\\N\t\\N\t\\N\n" +
			"tt0000002\tmovie\tZootopia\tZootopia\t0\t2016\t\\N\t\\N\t\\N\n"))
	if err != nil {
		t.Fatalf("parse titles: %v", err)
	}
	akas, err := imdb_datasets.Parse_akas(strings.NewReader(
		"titleId\tordering\ttitle\tregion\tlanguage\ttypes\tattributes\tisOriginalTitle\n" +
			"tt0000002\t1\tZootropolis: Město zvířat\tCZ\tcs\ttranslated\t\t0\n"))
	if err != nil {
		t.Fatalf("parse akas: %v", err)
	}
	index := imdb_datasets.New_index(titles)
	index.Index_akas(akas)

	server, _ := new_test_server_with_offline(t, imdb_datasets.New_matcher_source(index))
	if recorder := do_request(t, server, "PUT", "/api/v1/settings", `{"debug_imdb_search":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("enable debug api: status = %d", recorder.Code)
	}
	target := "/api/v1/debug/imdb/search?q=" + url.QueryEscape("Zootropolis: Město zvířat")
	recorder := do_request(t, server, "GET", target, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	response := decode[debug_imdb_search_response](t, recorder)
	if len(response.Results) != 1 {
		t.Fatalf("results = %+v, want one hit", response.Results)
	}
	hit := response.Results[0]
	if hit.Title != "Zootopia" || hit.Matched_title != "Zootropolis: Město zvířat" {
		t.Errorf("unexpected hit: %+v", hit)
	}

	target = "/api/v1/debug/imdb/search?q=" + url.QueryEscape("Asterix")
	recorder = do_request(t, server, "GET", target, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	response = decode[debug_imdb_search_response](t, recorder)
	if len(response.Results) != 1 || response.Results[0].Matched_title != "Asterix a Kleopatra" {
		t.Errorf("search for Asterix = %+v, want the Asterix a Kleopatra title", response.Results)
	}
}

func Test_Debug_imdb_search_not_persisted(t *testing.T) {
	server, store := new_test_server_with_offline(t, debug_offline{})
	if recorder := do_request(t, server, "PUT", "/api/v1/settings", `{"debug_imdb_search":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("enable debug api: status = %d", recorder.Code)
	}
	if _, ok, err := store.Config_get(context.Background(), "debug_imdb_search"); err != nil || ok {
		t.Fatalf("debug flag persisted: ok=%v err=%v", ok, err)
	}
	// A fresh server must have the debug api disabled.
	fresh, _ := new_test_server(t)
	recorder := do_request(t, fresh, "GET", "/api/v1/debug/imdb/search?q=Matrix", "")
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}
