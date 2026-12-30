<script>
  import { onMount } from 'svelte';
  import { api_get, api_send } from './api.js';
  import HeaderSearch from './HeaderSearch.svelte';
  import logo from './assets/logo.png';
  import Browse from './routes/Browse.svelte';
  import Detail from './routes/Detail.svelte';
  import Unmatched from './routes/Unmatched.svelte';
  import Actions from './routes/Actions.svelte';
  import Settings from './routes/Settings.svelte';

  function parse_hash() {
    const raw = window.location.hash.replace(/^#\/?/, '');
    const [name, ...rest] = raw.split('/');
    return { name: name || 'browse', param: rest.join('/') };
  }

  let route = $state(parse_hash());
  let browse_query = $state('');
  let background = $state(null);
  let previous = null;
  let notices = $state([]);
  let notice_seq = 0;

  function add_notice(notice) {
    const id = ++notice_seq;
    notices = [...notices, { id, ...notice }];
    setTimeout(() => {
      notices = notices.filter((n) => n.id !== id);
    }, 10000);
  }

  onMount(() => {
    const on_change = () => {
      route = parse_hash();
    };
    window.addEventListener('hashchange', on_change);
    if (!window.location.hash) {
      window.location.hash = '#/browse';
    }
    const poll = async () => {
      try {
        const next = await api_get('/api/v1/background');
        const prev = previous;
        if (prev) {
          if (prev.scan && prev.scan.running && next.scan && !next.scan.running) {
            const r = next.scan.result || {};
            if (next.scan.error) {
              add_notice({ kind: 'error', page: '/scan', text: 'Scan failed: ' + next.scan.error });
            } else {
              const parts = [];
              if (r.entries) parts.push(`${r.entries} entries`);
              if (r.new) parts.push(`${r.new} new`);
              if (r.skipped) parts.push(`${r.skipped} skipped`);
              if (r.errors && r.errors.length) parts.push(`${r.errors.length} errors`);
              add_notice({ kind: 'done', page: '/scan', text: parts.length ? 'Scan finished — ' + parts.join(', ') : 'Scan finished' });
            }
          }
          if (
            prev.match &&
            next.match &&
            !next.match.running &&
            (prev.match.running || (prev.match.id && next.match.id && prev.match.id !== next.match.id))
          ) {
            const r = next.match.result || {};
            if (next.match.error) {
              add_notice({ kind: 'error', page: '/match', text: 'Matching failed: ' + next.match.error });
            } else if (r.candidates) {
              const parts = [];
              if (r.matched) parts.push(`${r.matched} matched`);
              if (r.candidates) parts.push(`${r.candidates} candidate${r.candidates === 1 ? '' : 's'} to review`);
              add_notice({ kind: 'done', page: '/unmatched', text: 'Matching finished — ' + parts.join(', ') });
            } else {
              const parts = [];
              if (r.matched) parts.push(`${r.matched} matched`);
              if (r.unmatched) parts.push(`${r.unmatched} unmatched`);
              add_notice({ kind: 'done', page: '/match', text: parts.length ? 'Matching finished — ' + parts.join(', ') : 'Matching finished' });
            }
          }
          if (prev.datasets && prev.datasets.state === 'building' && next.datasets && next.datasets.state !== 'building') {
            if (next.datasets.state === 'ready') {
              add_notice({ kind: 'done', page: '/settings', text: 'IMDb index ready' });
            } else if (next.datasets.state === 'error') {
              add_notice({ kind: 'error', page: '/settings', text: 'IMDb index failed: ' + (next.datasets.message || 'unknown error') });
            }
          }
        }
        previous = next;
        background = next;
      } catch {
        // keep the previous status; the backend may be starting up
      }
    };
    poll();
    const timer = setInterval(poll, 1000);
    return () => {
      window.removeEventListener('hashchange', on_change);
      clearInterval(timer);
    };
  });

  const links = [
    ['browse', 'Browse'],
    ['unmatched', 'Unmatched'],
    ['scan', 'Actions'],
    ['settings', 'Settings'],
  ];

  let active_tasks = $derived(background ? tasks(background).filter((t) => t.active) : []);
  let active_task = $derived(active_tasks[0] || null);
  let active_percent = $derived(active_task ? active_task.percent() : 0);
  let active_label = $derived(active_task ? active_task.label : '');
  let extra_tasks = $derived(active_tasks.length - 1);

  // Dismissing hides the running-job toast; it reappears automatically once a
  // new background task starts (the current set of tasks is only compared so a
  // task that begins while another still runs is not missed).
  let dismissed = $state(false);
  let dismissed_key = '';
  let expanded = $state(false);
  let task_key = $derived(
    active_tasks
      .map((t) => t.name)
      .sort()
      .join(','),
  );
  $effect(() => {
    if (task_key !== dismissed_key) {
      dismissed = false;
      dismissed_key = task_key;
      expanded = false;
    }
    if (active_tasks.length <= 1) {
      expanded = false;
    }
  });

  function go_task(task) {
    if (!task) return;
    window.location.hash = '#' + task.page;
  }

  async function cancel_task(task) {
    let path = '/api/v1/background/cancel';
    const name = (task && task.name) || '';
    if (name.startsWith('scan:')) {
      const library = task.library ? `?library=${encodeURIComponent(task.library)}` : '';
      path = `/api/v1/scan/cancel${library}`;
    } else if (name.startsWith('match:')) {
      const library = task.library ? `?library=${encodeURIComponent(task.library)}` : '';
      path = `/api/v1/match/cancel${library}`;
    } else if (name === 'datasets') {
      path = '/api/v1/datasets/cancel';
    }
    try {
      await api_send(path, 'POST', {});
    } catch {
      // ignore; the status poll will reconcile state
    }
  }

  function go_notice(notice) {
    window.location.hash = '#' + notice.page;
  }

  function browse_search(q) {
    browse_query = q;
    window.location.hash = '#/browse';
  }

  function tasks(bg) {
    const items = [];
    const scans = Array.isArray(bg.scans)
      ? bg.scans
      : bg.scan
      ? [bg.scan]
      : [];
    for (const scan_job of scans) {
      if (!scan_job || !scan_job.running) continue;
      const p = scan_job.progress || {};
      items.push({
        name: scan_job.library ? `scan:${scan_job.library}` : `scan:${scan_job.id}`,
        library: scan_job.library || '',
        page: '/scan',
        active: true,
        get label() {
          return scan_job.library
            ? `Scanning ${scan_job.library} — ${p.phase || 'scanning'}`
            : `Scanning — ${p.phase || 'scanning'}`;
        },
        percent: () => (p.files_found ? Math.round((100 * (p.files_scanned || 0)) / p.files_found) : 0),
      });
    }
    const matches_bg = Array.isArray(bg.matches)
      ? bg.matches
      : bg.match
      ? [bg.match]
      : [];
    for (const match_job of matches_bg) {
      if (!match_job || !match_job.running) continue;
      const p = match_job.progress || {};
      items.push({
        name: match_job.library ? `match:${match_job.library}` : `match:${match_job.id}`,
        library: match_job.library || '',
        page: '/match',
        active: true,
        get label() {
          return p.title ? `Matching — ${p.title}` : 'Matching…';
        },
        percent: () => (p.total ? Math.round((100 * p.done) / p.total) : 0),
      });
    }
    if (bg.datasets && bg.datasets.state === 'building') {
      const d = bg.datasets;
      items.push({
        name: 'datasets',
        page: '/settings',
        active: true,
        get label() {
          if (d.step === 'fts') return 'Building IMDb index — full-text search';
          if (d.dataset) return `Importing IMDb data — ${d.dataset}`;
          return 'Importing IMDb data (background)';
        },
        percent: () => d.percent || 0,
      });
    }
    return items;
  }
</script>

<div class="toast-stack">
  {#if active_task && !dismissed}
    <div class="notification" role="status" aria-live="polite">
      <button class="notif-main" onclick={() => go_task(active_task)} title={active_label}>
        <span class="notif-dot" aria-hidden="true"></span>
        <span class="notif-label">{active_label}</span>
        {#if extra_tasks > 0}
          <span
            class="notif-more"
            role="button"
            tabindex="0"
            aria-label="Show all background tasks"
            aria-expanded={expanded}
            onclick={(e) => { e.stopPropagation(); expanded = !expanded; }}
            onkeydown={(e) => {
              e.stopPropagation();
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                expanded = !expanded;
              }
            }}
          >
            +{extra_tasks}
          </span>
        {/if}
        <span class="notif-percent">{active_percent}%</span>
      </button>
      {#if expanded}
        <ul class="notif-tasks">
          {#each active_tasks as task (task.name)}
            <li class="notif-task-row">
              <button class="notif-task" onclick={() => { go_task(task); expanded = false; }}>
                <span class="notif-dot" aria-hidden="true"></span>
                <span class="notif-label">{task.label}</span>
                <span class="notif-percent">{task.percent()}%</span>
              </button>
              <button
                class="notif-task-close"
                aria-label={`Stop ${task.name}`}
                title="Stop"
                onclick={(e) => { e.stopPropagation(); cancel_task(task); }}
              >
                &times;
              </button>
            </li>
          {/each}
        </ul>
      {/if}
      <div class="notif-bar"><div class="notif-fill" style={`width: ${active_percent}%`}></div></div>
      <button class="notif-close" aria-label="Stop and dismiss" title="Stop and dismiss" onclick={() => { api_send('/api/v1/background/cancel', 'POST', {}).catch(() => {}); dismissed = true; }}>
        ×
      </button>
    </div>
  {/if}

  {#each notices as notice (notice.id)}
    <div
      class={[
        'notification notice',
        notice.kind === 'error' && 'notification-error',
        notice.kind === 'done' && 'notification-done',
      ]}
      role="status"
      aria-live="polite"
    >
      <button class="notif-main" onclick={() => go_notice(notice)} title="View">
        <span class="notif-dot" aria-hidden="true"></span>
        <span class="notif-label">{notice.text}</span>
      </button>
      <button
        class="notif-close"
        aria-label="Dismiss notification"
        title="Dismiss"
        onclick={() => (notices = notices.filter((n) => n.id !== notice.id))}
      >
        ×
      </button>
    </div>
  {/each}
</div>

<header>
  <a class="brand" href="#/browse">
    <img class="brand-logo" src={logo} alt="Tomovee logo" />
    <span>Tomovee</span>
  </a>
  <nav>
    {#each links as [name, label]}
      <a
        class={{ active: route.name === name }}
        href={'#/' + name}
        onclick={() => {
          if (name === 'browse') browse_query = '';
        }}
      >{label}</a>
    {/each}
  </nav>
  <HeaderSearch onbrowse={browse_search} />
</header>

<main>
  {#if route.name === 'browse'}
    {#key browse_query}
      <Browse initial_q={browse_query} />
    {/key}
  {:else if route.name === 'title'}
    {#key route.param}
      <Detail id={route.param} />
    {/key}
  {:else if route.name === 'unmatched'}
    <Unmatched />
  {:else if route.name === 'scan' || route.name === 'match'}
    <Actions />
  {:else if route.name === 'settings'}
    <Settings />
  {:else}
    <p>Not found. <a href="#/browse">Go to browse</a>.</p>
  {/if}
</main>

<style>
  .toast-stack {
    position: fixed;
    right: 1.2rem;
    bottom: 1.2rem;
    z-index: 100;
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 0.6rem;
  }

  .notification {
    width: min(360px, calc(100vw - 2rem));
    background: var(--panel);
    border: 1px solid var(--border);
    border-radius: 10px;
    box-shadow: 0 6px 24px rgba(0, 0, 0, 0.45);
    overflow: hidden;
    animation: notif-in 0.18s ease-out;
  }

  .notification-done .notif-dot {
    background: var(--ok, #43a047);
    animation: none;
  }

  .notification-error {
    border-color: #b00020;
  }

  .notification-error .notif-dot {
    background: #b00020;
    animation: none;
  }

  .notice .notif-main {
    padding-bottom: 0.75rem;
  }

  .notif-main {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    width: 100%;
    background: transparent;
    color: var(--text);
    border: 0;
    border-radius: 0;
    padding: 0.75rem 2.4rem 0.55rem 0.9rem;
    font-size: 0.88rem;
    text-align: left;
    cursor: pointer;
  }

  .notif-main:hover {
    background: var(--panel-2);
  }

  .notif-dot {
    flex: 0 0 auto;
    width: 0.6rem;
    height: 0.6rem;
    border-radius: 50%;
    background: var(--accent);
    animation: notif-pulse 1.4s ease-in-out infinite;
  }

  .notif-label {
    flex: 1 1 auto;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .notif-more {
    flex: 0 0 auto;
    background: var(--panel-2);
    border: 1px solid var(--border);
    border-radius: 999px;
    padding: 0 0.45rem;
    font-size: 0.72rem;
    color: var(--muted);
  }

  .notif-percent {
    flex: 0 0 auto;
    font-variant-numeric: tabular-nums;
    color: var(--muted);
    font-size: 0.82rem;
  }

  .notif-bar {
    height: 3px;
    background: var(--panel-2);
    margin: 0 0.9rem 0.75rem;
    border-radius: 2px;
    overflow: hidden;
  }

  .notif-tasks {
    list-style: none;
    margin: 0;
    padding: 0 0.9rem 0.5rem;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .notif-task-row {
    display: flex;
    gap: 0.35rem;
    align-items: stretch;
  }

  .notif-task {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex: 1 1 auto;
    background: var(--panel-2);
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.35rem 0.6rem;
    font-size: 0.82rem;
    text-align: left;
    cursor: pointer;
  }

  .notif-task-close {
    flex: 0 0 auto;
    background: var(--panel-2);
    color: var(--muted);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.35rem 0.55rem;
    font-size: 1.05rem;
    line-height: 1;
    cursor: pointer;
  }

  .notif-task-close:hover {
    color: var(--text);
    border-color: #b00020;
  }

  .notif-task:hover {
    border-color: var(--accent);
  }

  .notif-fill {
    height: 100%;
    width: 0;
    background: var(--accent);
    transition: width 0.4s ease;
  }

  .notif-close {
    position: absolute;
    top: 0.3rem;
    right: 0.3rem;
    background: transparent;
    color: var(--muted);
    border: 0;
    border-radius: 4px;
    padding: 0.1rem 0.4rem;
    font-size: 1.1rem;
    line-height: 1;
    cursor: pointer;
  }

  .notif-close:hover {
    background: var(--panel-2);
    color: var(--text);
  }

  @keyframes notif-in {
    from {
      opacity: 0;
      transform: translateY(8px);
    }
    to {
      opacity: 1;
      transform: translateY(0);
    }
  }

  @keyframes notif-pulse {
    0%,
    100% {
      opacity: 1;
      transform: scale(1);
    }
    50% {
      opacity: 0.45;
      transform: scale(0.8);
    }
  }

  header {
    display: flex;
    align-items: center;
    gap: 2rem;
    flex-wrap: wrap;
    padding: 0.8rem 1.5rem;
    background: var(--panel);
    border-bottom: 1px solid var(--border);
    position: sticky;
    top: 0;
    z-index: 10;
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 0.55rem;
    font-weight: 700;
    letter-spacing: 0.02em;
    color: var(--text);
    text-decoration: none;
  }

  .brand-logo {
    height: 1.7rem;
    width: auto;
    display: block;
  }

  nav {
    display: flex;
    gap: 1.2rem;
  }

  nav a {
    color: var(--muted);
  }

  nav a.active {
    color: var(--text);
    font-weight: 600;
  }

  main {
    max-width: 1200px;
    margin: 0 auto;
    padding: 1.5rem;
  }
</style>
