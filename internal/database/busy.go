package database

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"modernc.org/sqlite"
)

// SQLite primary result codes that mean another connection holds a conflicting
// lock. Extended variants (SQLITE_BUSY_RECOVERY, SQLITE_BUSY_SNAPSHOT,
// SQLITE_BUSY_TIMEOUT, SQLITE_LOCKED_SHAREDCACHE) carry the primary code in
// their low byte.
const (
	sqlite_busy   = 5
	sqlite_locked = 6
)

var (
	busy_retry_base_delay  = 100 * time.Millisecond
	busy_retry_max_delay   = 800 * time.Millisecond
	busy_retry_max_retries = 12
)

// Is_busy reports whether err is a SQLite lock-contention error that another
// connection may release soon. It looks through wrapped errors and matches both
// primary and extended SQLite result codes.
func Is_busy(err error) bool {
	var sqlite_err *sqlite.Error
	if !errors.As(err, &sqlite_err) {
		return false
	}
	primary := sqlite_err.Code() & 0xff
	return primary == sqlite_busy || primary == sqlite_locked
}

// Retry_on_busy calls fn again after a short exponential backoff while it fails
// with a SQLite lock error, up to a bounded number of retries or until ctx is
// done. The busy_timeout pragma already waits on locks at the SQLite level, so
// reaching here means the holder outlasted that wait; giving it a little more
// time to commit lets transient contention resolve instead of failing the
// caller. fn must be safe to re-run from the start: with_tx relies on rolling
// back its failed transaction before the next attempt.
func Retry_on_busy[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	delay := busy_retry_base_delay
	for attempt := 0; ; attempt++ {
		value, err := fn()
		if !Is_busy(err) || attempt >= busy_retry_max_retries {
			return value, err
		}
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-timer.C:
		}
		if delay < busy_retry_max_delay {
			delay *= 2
			if delay > busy_retry_max_delay {
				delay = busy_retry_max_delay
			}
		}
	}
}

// Retry_busy is the error-only form of Retry_on_busy for operations that do
// not produce a value.
func Retry_busy(ctx context.Context, fn func() error) error {
	_, err := Retry_on_busy[struct{}](ctx, func() (struct{}, error) {
		return struct{}{}, fn()
	})
	return err
}

// exec_context runs a statement against the database, retrying on SQLITE_BUSY.
func (d *Database) exec_context(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return Retry_on_busy(ctx, func() (sql.Result, error) {
		return d.db.ExecContext(ctx, query, args...)
	})
}

// query runs a read query, retrying on SQLITE_BUSY when the statement starts.
func (d *Database) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return Retry_on_busy(ctx, func() (*sql.Rows, error) {
		return d.db.QueryContext(ctx, query, args...)
	})
}

// query_row scans a single-row query into dest, retrying on SQLITE_BUSY.
func (d *Database) query_row(ctx context.Context, dest []any, query string, args ...any) error {
	return Retry_busy(ctx, func() error {
		return d.db.QueryRowContext(ctx, query, args...).Scan(dest...)
	})
}

// scan_row scans a single-row query with a custom scanner, retrying on
// SQLITE_BUSY. It is used where the scanner takes a row_scanner rather than a
// dest slice.
func scan_row[T any](ctx context.Context, d *Database, scan func(row_scanner) (T, error), query string, args ...any) (T, error) {
	return Retry_on_busy(ctx, func() (T, error) {
		return scan(d.db.QueryRowContext(ctx, query, args...))
	})
}
