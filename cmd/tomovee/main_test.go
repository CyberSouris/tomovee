package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybersouris/tomovee/internal/config"
	"github.com/cybersouris/tomovee/internal/database"
	"github.com/cybersouris/tomovee/internal/imdb_datasets"
	"github.com/cybersouris/tomovee/internal/matcher"
	"github.com/cybersouris/tomovee/internal/matching"
	"github.com/cybersouris/tomovee/internal/metacache"
	"github.com/cybersouris/tomovee/internal/scanner"
)

func write_config(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func Test_string_list(t *testing.T) {
	var list string_list
	if got := list.String(); got != "" {
		t.Errorf("String() on empty = %q", got)
	}
	if err := list.Set("Movies"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := list.Set("Series"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := list.String(); got != "Movies,Series" {
		t.Errorf("String() = %q, want %q", got, "Movies,Series")
	}
}

func capture_stderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	old := os.Stderr
	os.Stderr = writer
	fn()
	_ = writer.Close()
	os.Stderr = old
	out, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(out)
}

func Test_build_logger(t *testing.T) {
	cases := []struct {
		name     string
		level    string
		emit     func(*slog.Logger)
		want_log bool
	}{
		{"debug at debug level", "debug", func(l *slog.Logger) { l.Debug("probe") }, true},
		{"info at info level", "info", func(l *slog.Logger) { l.Info("probe") }, true},
		{"warn at warn level", "warn", func(l *slog.Logger) { l.Warn("probe") }, true},
		{"error at error level", "error", func(l *slog.Logger) { l.Error("probe") }, true},
		{"info suppressed at error level", "error", func(l *slog.Logger) { l.Info("probe") }, false},
		{"info suppressed at warn level", "warn", func(l *slog.Logger) { l.Info("probe") }, false},
		{"degenerate case tolerated", "  ERROR ", func(l *slog.Logger) { l.Error("probe") }, true},
		{"unknown level falls back to info", "verbose", func(l *slog.Logger) { l.Info("probe") }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := capture_stderr(t, func() { tc.emit(build_logger(tc.level)) })
			got_log := strings.Contains(got, "probe")
			if got_log != tc.want_log {
				t.Errorf("logged=%v, want %v (output %q)", got_log, tc.want_log, got)
			}
		})
	}
}

func Test_build_matcher_sources(t *testing.T) {
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	plain := &config.Config{}
	subtitles, metadata := build_matcher_sources(store, plain, logger)
	if subtitles != nil || metadata != nil {
		t.Errorf("no keys: subtitles=%v metadata=%v, want both nil", subtitles, metadata)
	}

	only_tmdb := &config.Config{Api: config.Api_config{Tmdb_key: "key"}}
	subtitles, metadata = build_matcher_sources(nil, only_tmdb, logger)
	if subtitles != nil {
		t.Errorf("subtitles configured with no opensubtitles key")
	}
	if metadata == nil {
		t.Fatal("tmdb metadata nil with a key")
	}
	if _, ok := metadata.(*metacache.Cache); ok {
		t.Errorf("metadata wrapped in cache without a store")
	}

	both := &config.Config{Api: config.Api_config{
		Tmdb_key:              "tmdb",
		Opensubtitles_api_key: "os",
	}}
	subtitles, metadata = build_matcher_sources(store, both, logger)
	if subtitles == nil {
		t.Error("opensubtitles source nil with a key")
	}
	if _, ok := metadata.(*metacache.Cache); !ok {
		t.Errorf("metadata = %T, want *metacache.Cache", metadata)
	}
}

func Test_build_pipeline(t *testing.T) {
	ctx := context.Background()
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := store.Ensure_library(ctx, "Movies", "/media/movies", false); err != nil {
		t.Fatalf("ensure library: %v", err)
	}
	if err := store.Upsert_library(ctx, "Movies", "/media/movies", true); err != nil {
		t.Fatalf("enable library: %v", err)
	}

	cfg := &config.Config{
		Libraries:     map[string]string{"Movies": "/media/movies"},
		Watch_enabled: true,
	}
	p, err := build_pipeline(logger, cfg, store)
	if err != nil {
		t.Fatalf("build_pipeline: %v", err)
	}
	if p.matcher == nil {
		t.Error("matcher nil")
	}
	if p.metadata != nil {
		t.Errorf("metadata = %v, want nil without keys", p.metadata)
	}
	if p.status == nil {
		t.Error("datasets status nil")
	}
	if err := p.reload_sources(logger, store, cfg); err != nil {
		t.Fatalf("reload_sources without overrides: %v", err)
	}
	if cfg.Api.Tmdb_key != "" {
		t.Errorf("tmdb key unexpectedly set: %q", cfg.Api.Tmdb_key)
	}
}

func Test_reload_sources_applies_overrides(t *testing.T) {
	ctx := context.Background()
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	cfg := &config.Config{}
	p, err := build_pipeline(logger, cfg, store)
	if err != nil {
		t.Fatalf("build_pipeline: %v", err)
	}
	if err := store.Config_set(ctx, config.Override_tmdb_key, "saved-key"); err != nil {
		t.Fatalf("config_set: %v", err)
	}
	if err := p.reload_sources(logger, store, cfg); err != nil {
		t.Fatalf("reload_sources: %v", err)
	}
	if cfg.Api.Tmdb_key != "saved-key" {
		t.Errorf("tmdb key = %q, want %q", cfg.Api.Tmdb_key, "saved-key")
	}
	if p.metadata == nil {
		t.Error("metadata nil after override reload")
	}
}

func Test_load_config(t *testing.T) {
	path := write_config(t, `
watch_enabled: true
listen: "127.0.0.1:9090"
log_level: error
`)
	cfg, err := load_config([]string{"--config", path})
	if err != nil {
		t.Fatalf("load_config: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9090" {
		t.Errorf("listen = %q", cfg.Listen)
	}
	if cfg.Log_level != "error" {
		t.Errorf("log_level = %q", cfg.Log_level)
	}

	cfg, err = load_config([]string{"--config", path, "--log-level", "debug"})
	if err != nil {
		t.Fatalf("load_config with override: %v", err)
	}
	if cfg.Log_level != "debug" {
		t.Errorf("log_level override = %q, want debug", cfg.Log_level)
	}
}

func Test_load_config_env_vars(t *testing.T) {
	path := write_config(t, "listen: 127.0.0.1:9090\nlog_level: error\n")
	t.Setenv("TOMOVEE_CONFIG", path)
	t.Setenv("TOMOVEE_LISTEN", "127.0.0.1:8088")
	t.Setenv("TOMOVEE_LOG_LEVEL", "warn")

	cfg, err := load_config(nil)
	if err != nil {
		t.Fatalf("load_config via TOMOVEE_CONFIG: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8088" {
		t.Errorf("listen = %q, want 127.0.0.1:8088", cfg.Listen)
	}
	if cfg.Log_level != "warn" {
		t.Errorf("log_level = %q, want warn", cfg.Log_level)
	}

	// A CLI flag wins over the environment variable.
	cfg, err = load_config([]string{"--config", path, "--log-level", "debug"})
	if err != nil {
		t.Fatalf("load_config with flag: %v", err)
	}
	if cfg.Log_level != "debug" {
		t.Errorf("log_level = %q, want debug from CLI flag", cfg.Log_level)
	}
}

func Test_init_server_env_wins_over_saved_overrides(t *testing.T) {
	path := write_config(t, "listen: 127.0.0.1:9090\n")
	db_path := filepath.Join(t.TempDir(), "env-wins.db")
	t.Setenv("TOMOVEE_DATABASE_PATH", db_path)
	t.Setenv("TOMOVEE_API_TMDB_KEY", "env-key")
	t.Setenv("TOMOVEE_LISTEN", "127.0.0.1:8088")

	// Seed a persisted database override that must lose to the env variable.
	db, err := database.Open(db_path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err := database.New_store(db).Config_set(context.Background(), "api.tmdb_key", "db-key"); err != nil {
		t.Fatalf("seed override: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	cfg, _, opened, store, err := init_server([]string{"--config", path})
	if err != nil {
		t.Fatalf("init_server: %v", err)
	}
	defer opened.Close()

	if cfg.Listen != "127.0.0.1:8088" {
		t.Errorf("listen = %q, want 127.0.0.1:8088", cfg.Listen)
	}
	if cfg.Api.Tmdb_key != "env-key" {
		t.Errorf("effective tmdb_key = %q, want env-key", cfg.Api.Tmdb_key)
	}
	// The persisted key is still in the database for the web UI to display.
	stored, ok, err := store.Config_get(context.Background(), "api.tmdb_key")
	if err != nil || !ok {
		t.Fatalf("config get: %q, %v, %v", stored, ok, err)
	}
	if stored != "db-key" {
		t.Errorf("stored tmdb_key = %q, want db-key", stored)
	}
}

func Test_load_config_errors(t *testing.T) {
	if _, err := load_config([]string{"--bogus"}); err == nil {
		t.Error("unknown flag accepted")
	}
	if _, err := load_config([]string{"extra"}); err == nil {
		t.Error("positional argument accepted")
	}
	bad := write_config(t, "\tnot: [valid yaml")
	if _, err := load_config([]string{"--config", bad}); err == nil {
		t.Error("invalid yaml accepted")
	}
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	if _, err := load_config([]string{"--config", missing}); err != nil {
		t.Errorf("missing config should now be accepted, got: %v", err)
	}
}

func Test_load_config_extra_flags(t *testing.T) {
	path := write_config(t, "watch_enabled: true\n")
	var libraries string_list
	cfg, err := load_config([]string{"--config", path, "--library", "Movies", "--library", "TV"},
		func(fs *flag.FlagSet) { fs.Var(&libraries, "library", "scan a library") })
	if err != nil {
		t.Fatalf("load_config: %v", err)
	}
	if cfg == nil {
		t.Fatal("config nil")
	}
	if got := libraries.String(); got != "Movies,TV" {
		t.Errorf("extra flag parsed to %q, want %q", got, "Movies,TV")
	}
}

func Test_register_libraries(t *testing.T) {
	ctx := context.Background()
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)

	cfg := &config.Config{Libraries: map[string]string{
		"Movies": "/media/movies",
		"Series": "/media/series",
	}}
	if err := register_libraries(ctx, store, cfg, true); err != nil {
		t.Fatalf("register_libraries: %v", err)
	}
	libraries, err := store.List_libraries(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(libraries) != 2 {
		t.Fatalf("libraries = %d, want 2", len(libraries))
	}
	for _, library := range libraries {
		if !library.Enabled {
			t.Errorf("library %q not enabled", library.Name)
		}
	}

	cfg.Watch_enabled = true
	cfg.Libraries = map[string]string{"New": "/media/new"}
	if err := register_libraries(ctx, store, cfg, false); err != nil {
		t.Fatalf("second register: %v", err)
	}
	libraries, err = store.List_libraries(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(libraries) != 3 {
		t.Errorf("libraries = %d, want 3", len(libraries))
	}
}

func Test_register_libraries_error(t *testing.T) {
	ctx := context.Background()
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	store := database.New_store(d)
	_ = d.Close()
	cfg := &config.Config{Libraries: map[string]string{"Movies": "/media"}}
	if err := register_libraries(ctx, store, cfg, true); err == nil {
		t.Error("registering into a closed store succeeded")
	} else if !strings.Contains(err.Error(), "Movies") {
		t.Errorf("error %q does not name the failing library", err)
	}
}

func Test_open_database(t *testing.T) {
	cfg := &config.Config{Database_path: ":memory:"}
	db, err := open_database(cfg)
	if err != nil {
		t.Fatalf("open_database: %v", err)
	}
	defer db.Close()
	applied, err := db.Migrations_applied()
	if err != nil {
		t.Fatalf("migrations: %v", err)
	}
	if len(applied) == 0 {
		t.Error("no migrations applied")
	}
}

func Test_usage(t *testing.T) {
	out := capture_stderr(t, usage)
	if !strings.Contains(out, "Usage:") {
		t.Error("usage missing Usage banner")
	}
	if !strings.Contains(out, config.Default_config_path()) {
		t.Errorf("usage missing default config path %q", config.Default_config_path())
	}
}

func Test_listen_address(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"localhost:8080", "127.0.0.1:8080"},
		{"LOCALHOST:8080", "127.0.0.1:8080"},
		{"127.0.0.1:8080", "127.0.0.1:8080"},
		{"0.0.0.0:8080", "0.0.0.0:8080"},
		{"::1:8080", "::1:8080"},
		{"[::1]:8080", "[::1]:8080"},
		{"192.168.1.5:80", "192.168.1.5:80"},
		{"not-an-address", "not-an-address"},
	}
	for _, tc := range cases {
		if got := listen_address(tc.in); got != tc.want {
			t.Errorf("listen_address(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func Test_matching_configured(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want bool
	}{
		{"nothing", &config.Config{}, false},
		{"tmdb", &config.Config{Api: config.Api_config{Tmdb_key: "k"}}, true},
		{"opensubtitles", &config.Config{Api: config.Api_config{Opensubtitles_api_key: "k"}}, true},
		{"datasets", &config.Config{Imdb_datasets_path: "/path"}, true},
	}
	for _, tc := range cases {
		if got := matching_configured(tc.cfg); got != tc.want {
			t.Errorf("%s: matching_configured = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func Test_cmd_serve_config_error(t *testing.T) {
	if err := cmd_serve([]string{"--bogus"}); err == nil {
		t.Error("cmd_serve accepted an unknown flag")
	}
}

func Test_cmd_serve_poster_dir_error(t *testing.T) {
	poster_file := filepath.Join(t.TempDir(), "posters")
	if err := os.WriteFile(poster_file, []byte("x"), 0o644); err != nil {
		t.Fatalf("create poster file: %v", err)
	}
	path := write_config(t, `
watch_enabled: true
poster_cache_dir: `+poster_file+`
`)
	if err := cmd_serve([]string{"--config", path}); err == nil {
		t.Error("cmd_serve accepted a poster cache dir that is a file")
	}
}

// A database path that cannot be opened has to surface from init_server as an
// error with no partial results, so the caller never serves without a store.
func Test_init_server_database_error(t *testing.T) {
	// An existing directory cannot be opened as a SQLite file.
	db_path := t.TempDir()
	path := write_config(t, "database_path: "+db_path+"\n")

	cfg, logger, db, store, err := init_server([]string{"--config", path})
	if err == nil {
		_ = db.Close()
		t.Fatal("init_server accepted a database path that is a directory")
	}
	if cfg != nil || logger != nil || db != nil || store != nil {
		t.Errorf("partial results on error: cfg=%v logger=%v db=%v store=%v",
			cfg, logger, db, store)
	}
}

func Test_setup_poster_cache(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "posters")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	cache, err := setup_poster_cache(&config.Config{Poster_cache_dir: dir}, logger)
	if err != nil {
		t.Fatalf("setup_poster_cache: %v", err)
	}
	if cache == nil {
		t.Fatal("cache nil")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("poster cache dir not created: %v", err)
	}
}

// The cache is rooted at a directory that has to be creatable; one below a
// regular file is not.
func Test_setup_poster_cache_dir_error(t *testing.T) {
	file_path := filepath.Join(t.TempDir(), "posters")
	if err := os.WriteFile(file_path, []byte("x"), 0o644); err != nil {
		t.Fatalf("create file: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{Poster_cache_dir: filepath.Join(file_path, "sub")}

	if _, err := setup_poster_cache(cfg, logger); err == nil {
		t.Error("setup_poster_cache accepted a cache dir below a regular file")
	}
}

// copy_testdata copies a directory of committed sample files into dir, which
// the importer then treats as an ordinary IMDb export directory. It copies
// rather than pointing at the repository because the index database is written
// next to the exports.
func copy_testdata(t *testing.T, name string, dir string) string {
	t.Helper()
	source := filepath.Join("..", "..", "testdata", name)
	if err := os.CopyFS(dir, os.DirFS(source)); err != nil {
		t.Fatalf("copy %s: %v", source, err)
	}
	return dir
}

func Test_load_datasets_attaches_the_index(t *testing.T) {
	ctx := context.Background()
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	dir := copy_testdata(t, "imdb", t.TempDir())

	p, err := build_pipeline(logger, &config.Config{Imdb_datasets_path: dir}, store)
	if err != nil {
		t.Fatalf("build_pipeline: %v", err)
	}
	service := matching.New(store, p.matcher, nil, logger)

	// The build runs in a goroutine, so wait for the callback that releases the
	// startup matching run instead of racing it.
	ready := make(chan struct{})
	p.load_datasets(logger, dir, service, func() { close(ready) }, p.status)
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatal("load_datasets never signalled ready")
	}

	index := p.datasets.Load()
	if index == nil {
		t.Fatal("no index attached")
	}
	t.Cleanup(func() { _ = index.Close() })
	if index.Count() == 0 {
		t.Error("attached index is empty")
	}
	// attach_datasets is what hands the matcher its offline source, so a local
	// search proving out means the index is attached and not merely opened.
	if !p.matcher.Has_progressive_search() {
		t.Fatal("matcher has no progressive search source after load_datasets")
	}
	var hits []matcher.Offline_candidate
	if err := p.matcher.Search_progressive(ctx, "Breaking Bad", 0, scanner.Series,
		func(batch []matcher.Offline_candidate) { hits = append(hits, batch...) }); err != nil {
		t.Fatalf("Search_progressive: %v", err)
	}
	if len(hits) == 0 {
		t.Error("progressive search found nothing in the freshly loaded index")
	}
	if state := p.status.Snapshot().State; state != imdb_datasets.State_ready {
		t.Errorf("tracker state = %v, want ready", state)
	}
}

func Test_load_datasets_reports_a_bad_path(t *testing.T) {
	d, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := database.New_store(d)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	p, err := build_pipeline(logger, &config.Config{}, store)
	if err != nil {
		t.Fatalf("build_pipeline: %v", err)
	}
	service := matching.New(store, p.matcher, nil, logger)

	// A directory with no exports is the realistic failure. The callback still
	// has to fire, otherwise a bad path would wedge the startup matching run.
	ready := make(chan struct{})
	p.load_datasets(logger, t.TempDir(), service, func() { close(ready) }, p.status)
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatal("load_datasets never signalled ready for an unusable path")
	}
	if index := p.datasets.Load(); index != nil {
		_ = index.Close()
		t.Error("an index was attached for an unusable datasets path")
	}
	if p.matcher.Has_progressive_search() {
		t.Error("matcher has a progressive search source after a failed load")
	}
	snapshot := p.status.Snapshot()
	if snapshot.State != imdb_datasets.State_error {
		t.Errorf("tracker state = %v, want error", snapshot.State)
	}
	if snapshot.Message == "" {
		t.Error("tracker carries no failure message")
	}
}

func Test_cmd_scan_empty_library(t *testing.T) {
	dir := t.TempDir()
	path := write_config(t, `
watch_enabled: true
libraries:
  Movies: "`+dir+`"
scan:
  min_file_size_mb: 1
`)
	if err := cmd_scan([]string{"--config", path}); err != nil {
		t.Fatalf("cmd_scan: %v", err)
	}
}
