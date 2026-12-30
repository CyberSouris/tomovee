package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/cybersouris/tomovee/internal/imdb_datasets"
	"github.com/cybersouris/tomovee/internal/matching"
	"github.com/cybersouris/tomovee/internal/scan"
)

// job is a single background run and its most recent progress.
type job[R any, T any] struct {
	Id          string
	Started_at  time.Time
	Finished_at time.Time
	Running     bool
	Progress    R
	Result      *T
	Error       string
}

// pending_result carries the outcome of a queued run to the goroutine that
// submitted it.
type pending_result[T any] struct {
	result *T
	err    error
}

// pending_run is one queued job waiting for the manager's single slot. It is
// executed in FIFO order once the active job finishes.
type pending_run[R any, T any] struct {
	run  func(context.Context, func(R)) (*T, error)
	done chan pending_result[T]
}

// job_manager serializes background jobs of one kind and fans progress out to
// SSE subscribers.
type job_manager[R any, T any] struct {
	logger *slog.Logger
	mu     sync.Mutex
	job    *job[R, T]
	queue  []*pending_run[R, T]
	cancel context.CancelFunc
	subs   map[int]chan R
	next   int
	// mirror, when set, is called with every progress update this manager emits.
	// The server uses it to feed a shared fan-out so an SSE stream that connected
	// before a per-library job was created still receives its progress and its
	// terminal "done".
	mirror func(R)
}

// Err_job_running is returned when a job is already in progress.
var Err_job_running = errors.New("a job is already running")

// Err_too_many_subscribers is returned when an SSE feed already has the
// maximum number of concurrent subscribers, so a client cannot accumulate
// unbounded buffered-channel memory.
var Err_too_many_subscribers = errors.New("too many stream subscribers")

// max_subscribers caps the concurrent SSE connections a job feed admits.
const max_subscribers = 8

func new_job_manager[R any, T any](logger *slog.Logger) *job_manager[R, T] {
	return &job_manager[R, T]{logger: logger, subs: make(map[int]chan R)}
}

// Start launches a job in the background and returns a snapshot of it.
func (jm *job_manager[R, T]) Start(run func(context.Context, func(R)) (*T, error)) (*job[R, T], error) {
	ctx, cancel, snapshot, err := jm.begin()
	if err != nil {
		return nil, err
	}
	go func() {
		result, run_err := run(ctx, jm.report)
		jm.finish(result, run_err)
		cancel()
	}()
	return snapshot, nil
}

// Run_sync executes a job synchronously in the caller's goroutine while still
// keeping the manager's snapshot and SSE subscribers in sync. It lets callers
// that own their own scheduling (the folder watcher) surface their work in the
// global background status like any other job. It returns Err_job_running when
// another job is already in progress.
func (jm *job_manager[R, T]) Run_sync(run func(context.Context, func(R)) (*T, error)) (*T, error) {
	ctx, cancel, _, err := jm.begin()
	if err != nil {
		return nil, err
	}
	result, run_err := run(ctx, jm.report)
	jm.finish(result, run_err)
	cancel()
	return result, run_err
}

// Run_sync_queued is Run_sync with queueing: when another job is in progress
// the run is appended to the manager's FIFO queue instead of being rejected
// with Err_job_running, and the call blocks until the queued run actually
// completes so the caller receives its real result. The finishing job hands
// its slot to the next queued run, so queued work always runs after everything
// that preceded it while still surfacing in the global background status.
func (jm *job_manager[R, T]) Run_sync_queued(run func(context.Context, func(R)) (*T, error)) (*T, error) {
	for {
		ctx, cancel, _, err := jm.begin()
		if err == nil {
			result, run_err := run(ctx, jm.report)
			jm.finish(result, run_err)
			cancel()
			return result, run_err
		}
		if !errors.Is(err, Err_job_running) {
			return nil, err
		}
		pending := &pending_run[R, T]{run: run, done: make(chan pending_result[T], 1)}
		jm.mu.Lock()
		if jm.job == nil || !jm.job.Running {
			// The active job finished between the begin call above and this
			// enqueue, so nobody will ever drain the queue; retry and claim the
			// slot directly instead of waiting forever.
			jm.mu.Unlock()
			continue
		}
		jm.queue = append(jm.queue, pending)
		jm.mu.Unlock()
		outcome := <-pending.done
		return outcome.result, outcome.err
	}
}

// Start_queued is Start with FIFO queueing: when another job is running the
// run is appended to the queue instead of being rejected with Err_job_running,
// and the call returns immediately with a placeholder snapshot so the API can
// acknowledge the request. The finishing job hands its slot to the next queued
// run, which then surfaces in the global background status like a normal job.
func (jm *job_manager[R, T]) Start_queued(run func(context.Context, func(R)) (*T, error)) (*job[R, T], error) {
	for {
		snapshot, err := jm.Start(run)
		if err == nil {
			return snapshot, nil
		}
		if !errors.Is(err, Err_job_running) {
			return nil, err
		}
		pending := &pending_run[R, T]{run: run, done: make(chan pending_result[T], 1)}
		jm.mu.Lock()
		if jm.job == nil || !jm.job.Running {
			// The active job finished between the Start call above and this
			// enqueue, so nobody will ever drain the queue; retry and claim the
			// slot directly instead of leaving a run stuck in limbo.
			jm.mu.Unlock()
			continue
		}
		jm.queue = append(jm.queue, pending)
		jm.mu.Unlock()
		break
	}
	// Placeholder snapshot so the caller can acknowledge the request; the real
	// job replaces it in status/SSE once it dequeues.
	return &job[R, T]{
		Id:         fmt.Sprintf("%d", time.Now().UnixNano()),
		Started_at: time.Now(),
		Running:    true,
	}, nil
}

// begin claims the job slot for a new job, marking it running, and returns the
// derived context, its cancel function, and a snapshot suitable for the HTTP
// response. It returns Err_job_running when another job is in progress.
func (jm *job_manager[R, T]) begin() (context.Context, context.CancelFunc, *job[R, T], error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	if jm.job != nil && jm.job.Running {
		return nil, nil, nil, Err_job_running
	}
	ctx, cancel := context.WithCancel(context.Background())
	jm.cancel = cancel
	var zero R
	jm.job = &job[R, T]{
		Id:         fmt.Sprintf("%d", time.Now().UnixNano()),
		Started_at: time.Now(),
		Running:    true,
		Progress:   zero,
	}
	return ctx, cancel, jm.snapshot_locked(), nil
}

// finish records the outcome of a finished job and broadcasts a final progress
// update so SSE subscribers observe the transition. Failures are logged
// server-side; the surfaced error message stays generic so internal details
// never reach the API. When queued runs are waiting, the slot is handed to the
// next one in the same critical section, so a concurrent Start or Run_sync can
// never observe the free slot ahead of the queue.
func (jm *job_manager[R, T]) finish(result *T, err error) {
	jm.mu.Lock()
	done := jm.job
	if done == nil {
		jm.mu.Unlock()
		return
	}
	done.Running = false
	done.Finished_at = time.Now()
	done.Result = result
	if err != nil {
		jm.logger.Error("background job failed", "job_id", done.Id, "error", err)
		done.Error = "background job failed"
	}
	progress := done.Progress

	next := jm.next_pending_locked()
	if next == nil {
		jm.mu.Unlock()
		jm.broadcast(progress)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	jm.cancel = cancel
	var zero R
	jm.job = &job[R, T]{
		Id:         fmt.Sprintf("%d", time.Now().UnixNano()),
		Started_at: time.Now(),
		Running:    true,
		Progress:   zero,
	}
	jm.mu.Unlock()
	jm.broadcast(progress)

	queued_result, queued_err := next.run(ctx, jm.report)
	next.done <- pending_result[T]{result: queued_result, err: queued_err}
	jm.finish(queued_result, queued_err)
	cancel()
}

// next_pending_locked pops the oldest queued run, or nil when the queue is
// empty. It must be called with mu held.
func (jm *job_manager[R, T]) next_pending_locked() *pending_run[R, T] {
	if len(jm.queue) == 0 {
		return nil
	}
	next := jm.queue[0]
	jm.queue = jm.queue[1:]
	return next
}

// HTTP cancel handlers. They ask the relevant job manager(s) to stop the
// running work; the response is returned immediately, and clients poll the
// status/stream endpoints to observe completion.

func (s *Server) handle_scan_cancel(w http.ResponseWriter, r *http.Request) {
	if library := r.URL.Query().Get("library"); library != "" {
		s.scan_mu.Lock()
		mgr, ok := s.scan_jobs[library]
		s.scan_mu.Unlock()
		if ok && mgr != nil {
			mgr.Cancel()
		}
		write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
		return
	}
	s.jobs.Cancel()
	s.scan_mu.Lock()
	for _, mgr := range s.scan_jobs {
		mgr.Cancel()
	}
	s.scan_mu.Unlock()
	write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handle_match_cancel(w http.ResponseWriter, r *http.Request) {
	if library := r.URL.Query().Get("library"); library != "" {
		s.match_mu.Lock()
		mgr, ok := s.match_jobs[library]
		s.match_mu.Unlock()
		if ok && mgr != nil {
			mgr.Cancel()
		}
		write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
		return
	}
	s.matches.Cancel()
	s.match_mu.Lock()
	for _, mgr := range s.match_jobs {
		mgr.Cancel()
	}
	s.match_mu.Unlock()
	write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handle_datasets_cancel(w http.ResponseWriter, _ *http.Request) {
	if s.datasets != nil {
		s.datasets.Cancel()
	}
	write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handle_background_cancel(w http.ResponseWriter, _ *http.Request) {
	s.jobs.Cancel()
	s.scan_mu.Lock()
	for _, mgr := range s.scan_jobs {
		mgr.Cancel()
	}
	s.scan_mu.Unlock()
	s.matches.Cancel()
	s.match_mu.Lock()
	for _, mgr := range s.match_jobs {
		mgr.Cancel()
	}
	s.match_mu.Unlock()
	if s.datasets != nil {
		s.datasets.Cancel()
	}
	write_json(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// Cancel requests cancellation of the running job, if any.
func (jm *job_manager[R, T]) Cancel() {
	jm.mu.Lock()
	cancel := jm.cancel
	jm.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Snapshot returns a copy of the current job, or nil when none has run.
func (jm *job_manager[R, T]) Snapshot() *job[R, T] {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	return jm.snapshot_locked()
}

func (jm *job_manager[R, T]) snapshot_locked() *job[R, T] {
	if jm.job == nil {
		return nil
	}
	job_copy := *jm.job
	return &job_copy
}

// Subscribe registers a progress channel and returns it with an unsubscribe
// function. The current progress is delivered immediately when a job exists.
func (jm *job_manager[R, T]) Subscribe() (<-chan R, func(), error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	if len(jm.subs) >= max_subscribers {
		return nil, nil, Err_too_many_subscribers
	}
	id := jm.next
	jm.next++
	ch := make(chan R, 32)
	jm.subs[id] = ch
	if jm.job != nil {
		select {
		case ch <- jm.job.Progress:
		default:
		}
	}

	unsubscribe := func() {
		jm.mu.Lock()
		if existing, ok := jm.subs[id]; ok {
			delete(jm.subs, id)
			close(existing)
		}
		jm.mu.Unlock()
	}
	return ch, unsubscribe, nil
}

func (jm *job_manager[R, T]) report(progress R) {
	jm.mu.Lock()
	if jm.job != nil {
		jm.job.Progress = progress
	}
	jm.mu.Unlock()
	jm.broadcast(progress)
}

func (jm *job_manager[R, T]) broadcast(progress R) {
	jm.mu.Lock()
	subs := make([]chan R, 0, len(jm.subs))
	for _, ch := range jm.subs {
		subs = append(subs, ch)
	}
	mirror := jm.mirror
	jm.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- progress:
		default:
		}
	}
	if mirror != nil {
		mirror(progress)
	}
}

// fanout fans job progress out to SSE subscribers regardless of which job
// manager produced it. The scan and match streams subscribe to one of these, so
// a stream connected before a per-library job existed still sees that job's
// progress and its terminal "done" — otherwise a scan started for a selected
// library would run off-stream and leave the WebUI stuck in its busy state.
type fanout[R any] struct {
	mu   sync.Mutex
	subs map[int]chan R
	next int
}

func new_fanout[R any]() *fanout[R] {
	return &fanout[R]{subs: make(map[int]chan R)}
}

// Subscribe registers a progress channel and returns it with an unsubscribe
// function.
func (f *fanout[R]) Subscribe() (<-chan R, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.subs) >= max_subscribers {
		return nil, nil, Err_too_many_subscribers
	}
	id := f.next
	f.next++
	ch := make(chan R, 32)
	f.subs[id] = ch
	unsubscribe := func() {
		f.mu.Lock()
		if existing, ok := f.subs[id]; ok {
			delete(f.subs, id)
			close(existing)
		}
		f.mu.Unlock()
	}
	return ch, unsubscribe, nil
}

// publish sends one progress update to every subscriber, dropping subscribers
// whose buffer is full.
func (f *fanout[R]) publish(progress R) {
	f.mu.Lock()
	subs := make([]chan R, 0, len(f.subs))
	for _, ch := range f.subs {
		subs = append(subs, ch)
	}
	f.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- progress:
		default:
		}
	}
}

// ---------------------------------------------------------------------------
// Scan jobs

type job_response struct {
	Id          string        `json:"id"`
	Library     string        `json:"library,omitempty"`
	Started_at  string        `json:"started_at"`
	Finished_at string        `json:"finished_at,omitempty"`
	Running     bool          `json:"running"`
	Progress    progress_item `json:"progress"`
	Result      *result_item  `json:"result,omitempty"`
	Error       string        `json:"error,omitempty"`
}

type progress_item struct {
	Phase         string `json:"phase"`
	Path          string `json:"path,omitempty"`
	Files_found   int    `json:"files_found"`
	Files_scanned int    `json:"files_scanned"`
	New_files     int    `json:"new_files"`
	Skipped       int    `json:"skipped"`
	Errors        int    `json:"errors"`
	Entries       int    `json:"entries,omitempty"`
}

type result_item struct {
	Found   int      `json:"found"`
	Scanned int      `json:"scanned"`
	New     int      `json:"new"`
	Skipped int      `json:"skipped"`
	Missing int      `json:"missing"`
	Entries int      `json:"entries"`
	Errors  []string `json:"errors,omitempty"`
}

// pick_scan_job chooses which scan job the singular "scan" field of the
// status endpoints surfaces: a running scan always wins over finished ones,
// and the most recently started (or finished) scan wins within each class,
// with the id as a final tie-break. The choice must not depend on map
// iteration order, or the UI compares two different jobs on consecutive
// polls and re-fires its finished notification every time.
func pick_scan_job(scans []*job_response) *job_response {
	var best *job_response
	for _, job := range scans {
		if job == nil {
			continue
		}
		if best == nil || better_scan_job(job, best) {
			best = job
		}
	}
	return best
}

// better_scan_job reports whether scan a should surface instead of scan b.
func better_scan_job(a, b *job_response) bool {
	if a.Running != b.Running {
		return a.Running
	}
	if a.Started_at != b.Started_at {
		return a.Started_at > b.Started_at
	}
	if a.Finished_at != b.Finished_at {
		return a.Finished_at > b.Finished_at
	}
	return a.Id > b.Id
}

// pick_match_job is pick_scan_job for matching jobs: the singular "match"
// field surfaces the running match when one is active, otherwise the most
// recently finished one, independently of map iteration order.
func pick_match_job(matches []*match_job_response) *match_job_response {
	var best *match_job_response
	for _, job := range matches {
		if job == nil {
			continue
		}
		if best == nil || better_match_job(job, best) {
			best = job
		}
	}
	return best
}

// better_match_job reports whether match a should surface instead of match b.
func better_match_job(a, b *match_job_response) bool {
	if a.Running != b.Running {
		return a.Running
	}
	if a.Started_at != b.Started_at {
		return a.Started_at > b.Started_at
	}
	if a.Finished_at != b.Finished_at {
		return a.Finished_at > b.Finished_at
	}
	return a.Id > b.Id
}

func job_response_from(job *job[scan.Progress, scan.Result]) *job_response {
	if job == nil {
		return nil
	}
	response := &job_response{
		Id:         job.Id,
		Started_at: job.Started_at.UTC().Format(time.RFC3339),
		Running:    job.Running,
		Error:      job.Error,
		Progress: progress_item{
			Phase: job.Progress.Phase, Path: job.Progress.Path,
			Files_found: job.Progress.Files_found, Files_scanned: job.Progress.Files_scanned,
			New_files: job.Progress.New_files, Skipped: job.Progress.Skipped,
			Errors: job.Progress.Errors, Entries: job.Progress.Entries,
		},
	}
	if !job.Finished_at.IsZero() {
		response.Finished_at = job.Finished_at.UTC().Format(time.RFC3339)
	}
	if job.Result != nil {
		response.Result = &result_item{
			Found: job.Result.Found, Scanned: job.Result.Scanned, New: job.Result.New,
			Skipped: job.Result.Skipped, Missing: job.Result.Missing,
			Entries: job.Result.Entries, Errors: job.Result.Errors,
		}
	}
	return response
}

// scan_job_manager returns the per-library job manager, creating it on demand so
// each library can be scanned (and cancelled, and tracked) independently.
func (s *Server) scan_job_manager(name string) *job_manager[scan.Progress, scan.Result] {
	s.scan_mu.Lock()
	defer s.scan_mu.Unlock()
	if s.scan_jobs == nil {
		s.scan_jobs = make(map[string]*job_manager[scan.Progress, scan.Result])
	}
	if mgr, ok := s.scan_jobs[name]; ok {
		return mgr
	}
	mgr := new_job_manager[scan.Progress, scan.Result](s.logger)
	mgr.mirror = s.scan_feed.publish
	s.scan_jobs[name] = mgr
	return mgr
}

func (s *Server) match_job_manager(name string) *job_manager[matching.Progress, matching.Result] {
	s.match_mu.Lock()
	defer s.match_mu.Unlock()
	if s.match_jobs == nil {
		s.match_jobs = make(map[string]*job_manager[matching.Progress, matching.Result])
	}
	if mgr, ok := s.match_jobs[name]; ok {
		return mgr
	}
	mgr := new_job_manager[matching.Progress, matching.Result](s.logger)
	mgr.mirror = s.match_feed.publish
	s.match_jobs[name] = mgr
	return mgr
}

// decode_optional_body decodes a JSON request body when one is present; an
// empty body is fine, a malformed one writes the failure response.
func decode_optional_body(w http.ResponseWriter, body io.ReadCloser, out any) bool {
	if body == nil {
		return true
	}
	if err := json.NewDecoder(body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
		write_error(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// resolve_library_names falls back to every enabled library when the request
// did not name any.
func (s *Server) resolve_library_names(ctx context.Context, names []string) []string {
	if len(names) > 0 {
		return names
	}
	libs, err := s.store.Enabled_libraries(ctx)
	if err != nil {
		return names
	}
	resolved := make([]string, 0, len(libs))
	for _, library := range libs {
		resolved = append(resolved, library.Name)
	}
	return resolved
}

// ensure_matching_configured writes the failure response and reports false
// when matching is missing or has no source to match against.
func (s *Server) ensure_matching_configured(w http.ResponseWriter) bool {
	if s.matching == nil || s.matcher == nil {
		write_error(w, http.StatusServiceUnavailable, "matching is not configured")
		return false
	}
	if !s.matcher.Has_sources() {
		write_error(w, http.StatusServiceUnavailable, s.matching_unavailable_message())
		return false
	}
	return true
}

// write_scan_jobs answers a per-library scan start with one job response per
// library, plus the first job under "job" for single-job clients.
func write_scan_jobs(w http.ResponseWriter, started []*job[scan.Progress, scan.Result], names []string) {
	jobs := make([]*job_response, 0, len(started))
	for i, job := range started {
		resp := job_response_from(job)
		resp.Library = names[i]
		jobs = append(jobs, resp)
	}
	response := map[string]any{"jobs": jobs}
	if len(jobs) > 0 {
		response["job"] = jobs[0]
	}
	write_json(w, http.StatusAccepted, response)
}

// write_match_jobs answers a per-library match start with one job response per
// library, plus the first job under "job" for single-job clients.
func write_match_jobs(w http.ResponseWriter, started []*job[matching.Progress, matching.Result], names []string) {
	jobs := make([]*match_job_response, 0, len(started))
	for i, job := range started {
		resp := match_job_response_from(job)
		resp.Library = names[i]
		jobs = append(jobs, resp)
	}
	response := map[string]any{"jobs": jobs, "matches": jobs}
	if len(jobs) > 0 {
		response["job"] = jobs[0]
	}
	write_json(w, http.StatusAccepted, response)
}

func (s *Server) handle_scan_start(w http.ResponseWriter, r *http.Request) {
	if s.scanner == nil {
		write_error(w, http.StatusServiceUnavailable, "scanner is not configured")
		return
	}
	var request struct {
		Libraries []string `json:"libraries"`
		// Force drops the selected libraries' derived catalog before scanning,
		// so unchanged files are rebuilt from scratch. See Scanner.Force_libraries.
		Force bool `json:"force"`
	}
	if !decode_optional_body(w, r.Body, &request) {
		return
	}
	names := s.resolve_library_names(r.Context(), request.Libraries)

	run := func(ctx context.Context, progress func(scan.Progress), libraries []string) (*scan.Result, error) {
		if request.Force {
			return s.scanner.Force_libraries(ctx, libraries, progress)
		}
		return s.scanner.Run_libraries(ctx, libraries, progress)
	}

	if len(names) == 0 {
		job, err := s.jobs.Start(func(ctx context.Context, progress func(scan.Progress)) (*scan.Result, error) {
			return run(ctx, progress, nil)
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a scan is already running"))
			return
		}
		write_json(w, http.StatusAccepted, job_response_from(job))
		return
	}

	started := make([]*job[scan.Progress, scan.Result], 0, len(names))
	for _, name := range names {
		name := name
		mgr := s.scan_job_manager(name)
		job, err := mgr.Start(func(ctx context.Context, progress func(scan.Progress)) (*scan.Result, error) {
			return run(ctx, progress, []string{name})
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a scan is already running for "+name))
			return
		}
		started = append(started, job)
	}
	write_scan_jobs(w, started, names)
}

// all_scan_jobs snapshots the global and every per-library scan job, tagged with
// the library they belong to (empty for the global one).
func (s *Server) all_scan_jobs() []*job_response {
	scans := make([]*job_response, 0)
	if snap := s.jobs.Snapshot(); snap != nil {
		response := job_response_from(snap)
		response.Library = ""
		scans = append(scans, response)
	}
	s.scan_mu.Lock()
	for lib, mgr := range s.scan_jobs {
		if snap := mgr.Snapshot(); snap != nil {
			response := job_response_from(snap)
			response.Library = lib
			scans = append(scans, response)
		}
	}
	s.scan_mu.Unlock()
	return scans
}

func (s *Server) all_match_jobs() []*match_job_response {
	matches := make([]*match_job_response, 0)
	if snap := s.matches.Snapshot(); snap != nil {
		resp := match_job_response_from(snap)
		resp.Library = ""
		matches = append(matches, resp)
	}
	s.match_mu.Lock()
	for lib, mgr := range s.match_jobs {
		if snap := mgr.Snapshot(); snap != nil {
			resp := match_job_response_from(snap)
			resp.Library = lib
			matches = append(matches, resp)
		}
	}
	s.match_mu.Unlock()
	return matches
}

func (s *Server) handle_scan_status(w http.ResponseWriter, _ *http.Request) {
	scans := s.all_scan_jobs()
	first := pick_scan_job(scans)
	write_json(w, http.StatusOK, map[string]any{"job": first, "scans": scans, "jobs": scans})
}

// Watch_scan runs a scan synchronously through the same job manager the manual
// scan endpoint uses, so folder-watcher triggers surface in the global
// background status and SSE feed. It returns scan.Err_scan_in_progress when
// another scan is already running, so the watcher can skip its round instead
// of colliding with a manual scan.
func (s *Server) Watch_scan(_ context.Context, names []string) (*scan.Result, error) {
	if s.scanner == nil {
		return nil, errors.New("scanner is not configured")
	}
	result, err := s.jobs.Run_sync(func(ctx context.Context, progress func(scan.Progress)) (*scan.Result, error) {
		return s.scanner.Run_libraries(ctx, names, progress)
	})
	if errors.Is(err, Err_job_running) {
		return nil, scan.Err_scan_in_progress
	}
	return result, err
}

// background_status aggregates the state of every background activity (folder
// scans, matching runs, and the offline IMDb index build) so the UI can show a
// single global progress indicator.
type background_status struct {
	Scan     *job_response         `json:"scan,omitempty"`
	Scans    []*job_response       `json:"scans,omitempty"`
	Match    *match_job_response   `json:"match,omitempty"`
	Matches  []*match_job_response `json:"matches,omitempty"`
	Datasets *imdb_datasets.Status `json:"datasets,omitempty"`
}

func (s *Server) handle_background_status(w http.ResponseWriter, _ *http.Request) {
	datasets := (*imdb_datasets.Status)(nil)
	if s.datasets != nil {
		status := s.datasets.Snapshot()
		datasets = &status
	}
	scans := s.all_scan_jobs()
	matches := s.all_match_jobs()

	first := pick_scan_job(scans)
	first_match := pick_match_job(matches)
	write_json(w, http.StatusOK, background_status{
		Scan:     first,
		Scans:    scans,
		Match:    first_match,
		Matches:  matches,
		Datasets: datasets,
	})
}

func (s *Server) handle_scan_stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		write_error(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	progress, unsubscribe, err := s.scan_feed.Subscribe()
	if err != nil {
		write_error(w, http.StatusServiceUnavailable, "too many scan stream subscribers")
		return
	}
	defer unsubscribe()

	send := func(event string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	send("status", map[string]any{"job": pick_scan_job(s.all_scan_jobs())})

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case update, ok := <-progress:
			if !ok {
				return
			}
			event := "progress"
			if update.Phase == "done" {
				event = "done"
			}
			if !send(event, map[string]any{"progress": progress_item{
				Phase: update.Phase, Path: update.Path, Files_found: update.Files_found,
				Files_scanned: update.Files_scanned, New_files: update.New_files,
				Skipped: update.Skipped, Errors: update.Errors,
			}}) {
				return
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Matching jobs

type match_job_response struct {
	Id          string              `json:"id"`
	Library     string              `json:"library,omitempty"`
	Started_at  string              `json:"started_at"`
	Finished_at string              `json:"finished_at,omitempty"`
	Running     bool                `json:"running"`
	Progress    match_progress_item `json:"progress"`
	Result      *match_result_item  `json:"result,omitempty"`
	Error       string              `json:"error,omitempty"`
}

type match_progress_item struct {
	Phase     string `json:"phase"`
	Title     string `json:"title,omitempty"`
	Total     int    `json:"total"`
	Done      int    `json:"done"`
	Matched   int    `json:"matched"`
	Unmatched int    `json:"unmatched"`
	Errors    int    `json:"errors"`
}

type match_result_item struct {
	Total      int      `json:"total"`
	Matched    int      `json:"matched"`
	Unmatched  int      `json:"unmatched"`
	Candidates int      `json:"candidates,omitempty"`
	Errors     []string `json:"errors,omitempty"`
}

func match_job_response_from(job *job[matching.Progress, matching.Result]) *match_job_response {
	if job == nil {
		return nil
	}
	response := &match_job_response{
		Id:         job.Id,
		Started_at: job.Started_at.UTC().Format(time.RFC3339),
		Running:    job.Running,
		Error:      job.Error,
		Progress: match_progress_item{
			Phase: job.Progress.Phase, Title: job.Progress.Title,
			Total: job.Progress.Total, Done: job.Progress.Done,
			Matched: job.Progress.Matched, Unmatched: job.Progress.Unmatched,
			Errors: job.Progress.Errors,
		},
	}
	if !job.Finished_at.IsZero() {
		response.Finished_at = job.Finished_at.UTC().Format(time.RFC3339)
	}
	if job.Result != nil {
		response.Result = &match_result_item{
			Total: job.Result.Total, Matched: job.Result.Matched,
			Unmatched: job.Result.Unmatched, Candidates: job.Result.Candidates,
			Errors: job.Result.Errors,
		}
	}
	return response
}

// Auto_match starts a background matching run at server startup, if matching
// is configured. It never blocks and is idempotent when a run is in progress.
func (s *Server) Auto_match() {
	if s.matching == nil {
		return
	}
	_, _ = s.matches.Start(func(ctx context.Context, progress func(matching.Progress)) (*matching.Result, error) {
		return s.matching.Run(ctx, nil, progress)
	})
}

func (s *Server) handle_match_start(w http.ResponseWriter, r *http.Request) {
	if !s.ensure_matching_configured(w) {
		return
	}
	var request struct {
		Libraries []string `json:"libraries"`
	}
	if !decode_optional_body(w, r.Body, &request) {
		return
	}
	names := s.resolve_library_names(r.Context(), request.Libraries)

	if len(names) == 0 {
		job, err := s.matches.Start(func(ctx context.Context, progress func(matching.Progress)) (*matching.Result, error) {
			return s.matching.Run(ctx, nil, progress)
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a matching job is already running"))
			return
		}
		write_json(w, http.StatusAccepted, match_job_response_from(job))
		return
	}

	started := make([]*job[matching.Progress, matching.Result], 0, len(names))
	for _, name := range names {
		name := name
		mgr := s.match_job_manager(name)
		job, err := mgr.Start(func(ctx context.Context, progress func(matching.Progress)) (*matching.Result, error) {
			return s.matching.Run(ctx, []string{name}, progress)
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a matching job is already running for "+name))
			return
		}
		started = append(started, job)
	}
	write_match_jobs(w, started, names)
}

// handle_rematch_all_start starts a background rematch run over every known
// entry. It goes through the same job manager as the Match button, so it shares
// the progress stream, and queues behind a running match job instead of failing
// with a conflict. A plain run re-matches every entry but leaves entries it can
// no longer match as they were; force drops each entry's existing match before
// re-evaluating it, so stale matches disappear instead of lingering.
func (s *Server) handle_rematch_all_start(w http.ResponseWriter, r *http.Request) {
	if !s.ensure_matching_configured(w) {
		return
	}
	var request struct {
		Libraries []string `json:"libraries"`
		// Force throws away the matches found so far before re-matching, so the
		// catalog reflects exactly what the current matcher produces. See
		// Matching.Run_force_rematch.
		Force bool `json:"force"`
	}
	if !decode_optional_body(w, r.Body, &request) {
		return
	}
	names := s.resolve_library_names(r.Context(), request.Libraries)

	rematch := s.rematch_run(request.Force)

	if len(names) == 0 {
		job, err := s.matches.Start_queued(func(ctx context.Context, progress func(matching.Progress)) (*matching.Result, error) {
			return rematch(ctx, nil, progress)
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a matching job is already running"))
			return
		}
		write_json(w, http.StatusAccepted, match_job_response_from(job))
		return
	}

	started := make([]*job[matching.Progress, matching.Result], 0, len(names))
	for _, name := range names {
		name := name
		mgr := s.match_job_manager(name)
		job, err := mgr.Start_queued(func(ctx context.Context, progress func(matching.Progress)) (*matching.Result, error) {
			return rematch(ctx, []string{name}, progress)
		})
		if err != nil {
			write_error(w, http.StatusConflict, job_running_error("a matching job is already running for "+name))
			return
		}
		started = append(started, job)
	}
	write_match_jobs(w, started, names)
}

// rematch_run picks the background rematch flavour a request asked for: force
// drops each entry's existing match before re-evaluating it, while a plain run
// only refreshes entries that still match confidently. Both share the matching
// job manager and progress stream.
func (s *Server) rematch_run(force bool) func(context.Context, []string, func(matching.Progress)) (*matching.Result, error) {
	if force {
		return s.matching.Run_force_rematch
	}
	return s.matching.Run_rematch
}

// matching_unavailable_message explains why the background matching job cannot
// run, so users see what to configure instead of a dead-end error.
func (s *Server) matching_unavailable_message() string {
	datasets := ""
	var tmdb, open_subtitles string
	if s.cfg != nil {
		datasets = s.cfg.Imdb_datasets_path
		tmdb = s.cfg.Api.Tmdb_key
		open_subtitles = s.cfg.Api.Opensubtitles_api_key
	}
	if datasets != "" {
		percent := s.datasets_percent()
		if s.datasets_building() {
			return fmt.Sprintf("matching is configured but the local IMDb index is still being built in the background (%d%% done). Matching becomes available automatically once it finishes.", percent)
		}
		return "matching is configured but the local IMDb index failed to load. Check the tomovee log for errors."
	}
	if tmdb != "" || open_subtitles != "" {
		return "matching sources are configured but unavailable. Check the tomovee log for errors."
	}
	return "matching is not configured: set the tmdb_key and/or opensubtitles_api_key under api, or point imdb_datasets_path at your IMDb dataset exports in the config file, then restart."
}

func (s *Server) datasets_building() bool {
	return s.datasets != nil && s.datasets.Snapshot().State == imdb_datasets.State_building
}

func (s *Server) datasets_percent() int {
	if s.datasets == nil {
		return 0
	}
	return s.datasets.Snapshot().Percent
}

func (s *Server) handle_match_status(w http.ResponseWriter, _ *http.Request) {
	matches := make([]*match_job_response, 0)
	if snap := s.matches.Snapshot(); snap != nil {
		resp := match_job_response_from(snap)
		resp.Library = ""
		matches = append(matches, resp)
	}
	s.match_mu.Lock()
	for lib, mgr := range s.match_jobs {
		if snap := mgr.Snapshot(); snap != nil {
			resp := match_job_response_from(snap)
			resp.Library = lib
			matches = append(matches, resp)
		}
	}
	s.match_mu.Unlock()
	first := pick_match_job(matches)
	write_json(w, http.StatusOK, map[string]any{"job": first, "jobs": matches, "matches": matches})
}

func (s *Server) handle_match_stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		write_error(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	progress, unsubscribe, err := s.match_feed.Subscribe()
	if err != nil {
		write_error(w, http.StatusServiceUnavailable, "too many match stream subscribers")
		return
	}
	defer unsubscribe()

	send := func(event string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	send("status", map[string]any{"job": pick_match_job(s.all_match_jobs())})

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case update, ok := <-progress:
			if !ok {
				return
			}
			event := "progress"
			if update.Phase == "done" {
				event = "done"
			}
			if !send(event, map[string]any{"progress": match_progress_item{
				Phase: update.Phase, Title: update.Title, Total: update.Total,
				Done: update.Done, Matched: update.Matched,
				Unmatched: update.Unmatched, Errors: update.Errors,
			}}) {
				return
			}
		}
	}
}

func job_running_error(message string) string {
	return message
}
