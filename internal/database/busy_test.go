package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func set_busy_retry_for_test(t *testing.T, base_delay time.Duration, max_retries int) {
	t.Helper()
	old_delay, old_retries := busy_retry_base_delay, busy_retry_max_retries
	busy_retry_base_delay, busy_retry_max_retries = base_delay, max_retries
	t.Cleanup(func() {
		busy_retry_base_delay, busy_retry_max_retries = old_delay, old_retries
	})
}

// make_busy_error produces a genuine *sqlite.Error with primary code
// SQLITE_BUSY by holding an EXCLUSIVE lock from one connection and writing
// from another with busy_timeout(0).
func make_busy_error(ctx context.Context, t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(path)+"?_pragma=busy_timeout(0)")
	must_no_err(t, err, "open busy db")
	t.Cleanup(func() { _ = db.Close() })
	holder, err := db.Conn(ctx)
	must_no_err(t, err, "holder conn")
	t.Cleanup(func() { _ = holder.Close() })
	writer, err := db.Conn(ctx)
	must_no_err(t, err, "writer conn")
	t.Cleanup(func() { _ = writer.Close() })

	_, err = holder.ExecContext(ctx, "CREATE TABLE t (id INTEGER)")
	must_no_err(t, err, "create table")
	_, err = holder.ExecContext(ctx, "BEGIN EXCLUSIVE")
	must_no_err(t, err, "begin exclusive")
	_, err = writer.ExecContext(ctx, "INSERT INTO t VALUES (1)")
	if err == nil {
		t.Fatal("expected SQLITE_BUSY while another connection holds EXCLUSIVE")
	}
	return err
}

func Test_is_busy_detects_sqlite_lock_errors(t *testing.T) {
	ctx := context.Background()
	busy := make_busy_error(ctx, t)
	if !Is_busy(busy) {
		t.Errorf("Is_busy(%v) = false, want true", busy)
	}
	wrapped := fmt.Errorf("write: %w", busy)
	if !Is_busy(wrapped) {
		t.Errorf("Is_busy(%v) = false, want true for wrapped busy error", wrapped)
	}
	if Is_busy(errors.New("database is locked")) {
		t.Error("Is_busy accepted a plain error whose text mentions a lock")
	}
	if Is_busy(nil) {
		t.Error("Is_busy(nil) = true, want false")
	}
}

func Test_retry_on_busy_succeeds_after_contention(t *testing.T) {
	ctx := context.Background()
	set_busy_retry_for_test(t, time.Millisecond, 4)
	busy := make_busy_error(ctx, t)

	attempts := 0
	value, err := Retry_on_busy(ctx, func() (int, error) {
		attempts++
		if attempts < 3 {
			return 0, busy
		}
		return 42, nil
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if value != 42 || attempts != 3 {
		t.Errorf("value=%d attempts=%d, want 42 and 3", value, attempts)
	}
}

func Test_retry_on_busy_stops_after_budget(t *testing.T) {
	ctx := context.Background()
	set_busy_retry_for_test(t, time.Millisecond, 3)
	busy := make_busy_error(ctx, t)

	attempts := 0
	_, err := Retry_on_busy(ctx, func() (struct{}, error) {
		attempts++
		return struct{}{}, busy
	})
	if !Is_busy(err) {
		t.Fatalf("err = %v, want SQLITE_BUSY", err)
	}
	if attempts != 4 {
		t.Errorf("attempts = %d, want 4 (initial call + 3 retries)", attempts)
	}
}

func Test_retry_on_busy_stops_when_context_is_done(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	set_busy_retry_for_test(t, 20*time.Millisecond, 10)
	busy := make_busy_error(context.Background(), t)

	attempts := 0
	_, err := Retry_on_busy(ctx, func() (struct{}, error) {
		attempts++
		if attempts == 2 {
			cancel()
		}
		return struct{}{}, busy
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
}

func Test_store_retries_sqlite_busy_write(t *testing.T) {
	ctx := context.Background()
	set_busy_retry_for_test(t, 10*time.Millisecond, 8)

	path := filepath.Join(t.TempDir(), "contended.db")
	dsn := "file:" + url.PathEscape(path) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(0)"
	raw, err := sql.Open("sqlite", dsn)
	must_no_err(t, err, "open contended db")
	t.Cleanup(func() { _ = raw.Close() })
	d := &Database{db: raw}
	must_no_err(t, d.migrate(), "migrate contended db")
	store := New_store(d)
	_, err = store.Upsert_catalog_entry(ctx, Catalog_entry{Media_type: "movie", Title: "Seed"})
	must_no_err(t, err, "seed")

	holder, err := raw.Conn(ctx)
	must_no_err(t, err, "holder conn")
	t.Cleanup(func() { _ = holder.Close() })
	_, err = holder.ExecContext(ctx, "BEGIN EXCLUSIVE")
	must_no_err(t, err, "begin exclusive")

	// With retries disabled the lock must surface as SQLITE_BUSY, proving the
	// contention is real before checking that the retry loop resolves it.
	set_busy_retry_for_test(t, 10*time.Millisecond, 0)
	_, err = store.Upsert_catalog_entry(ctx, Catalog_entry{Media_type: "movie", Title: "Blocked"})
	if !Is_busy(err) {
		t.Fatalf("err = %v, want SQLITE_BUSY while lock is held", err)
	}

	set_busy_retry_for_test(t, 10*time.Millisecond, 8)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = holder.ExecContext(ctx, "COMMIT")
	}()
	_, err = store.Upsert_catalog_entry(ctx, Catalog_entry{Media_type: "movie", Title: "Retried"})
	if err != nil {
		t.Fatalf("upsert after lock release: %v", err)
	}
}
