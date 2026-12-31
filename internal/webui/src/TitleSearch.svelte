<script>
  import { onDestroy } from 'svelte';

  let {
    query = $bindable(''),
    year = $bindable(''),
    media_type = '',
    placeholder = 'Search by title…',
    onselect,
  } = $props();

  let suggestions = $state([]);
  let open = $state(false);
  let busy = $state(false);
  let error = $state('');
  let highlight = $state(-1);
  let controller = null;
  let seen = new Set();

  function suggestion_key(item) {
    return [item.tmdb_id || 0, item.imdb_id || '', item.title || '', item.year || 0].join('|');
  }

  function id_suggestion(q) {
    if (/^tt\d+$/i.test(q)) {
      return { tmdb_id: 0, imdb_id: q.toLowerCase(), media_type, title: q, is_id: true };
    }
    if (/^\d+$/.test(q)) {
      return { tmdb_id: Number(q), imdb_id: '', media_type, title: q, is_id: true };
    }
    return null;
  }

  function append_suggestions(items) {
    const fresh = [];
    for (const item of items) {
      const key = suggestion_key(item);
      if (seen.has(key)) continue;
      seen.add(key);
      fresh.push(item);
    }
    if (fresh.length) suggestions = [...suggestions, ...fresh];
  }

  function handle_block(block) {
    let event = '';
    let data = null;
    for (const line of block.split('\n')) {
      if (line.startsWith('event: ')) event = line.slice(7).trim();
      if (line.startsWith('data: ')) {
        try {
          data = JSON.parse(line.slice(6));
        } catch {
          // Ignore malformed event payloads.
        }
      }
    }
    if (event === 'results' && data && Array.isArray(data.results)) {
      append_suggestions(data.results);
    } else if (event === 'error' && data) {
      error = data.error || 'Search failed';
    }
  }

  function abort_pending() {
    if (controller) {
      controller.abort();
      controller = null;
    }
    busy = false;
  }

  async function search() {
    const q = query.trim();
    if (q.length < 2) {
      error = 'Enter at least two characters to search.';
      return;
    }
    abort_pending();
    controller = new AbortController();
    const signal = controller.signal;
    busy = true;
    error = '';
    suggestions = [];
    seen = new Set();
    highlight = -1;
    open = true;

    const direct = id_suggestion(q);
    if (direct) append_suggestions([direct]);

    const params = new URLSearchParams({ q });
    if (media_type) params.set('media_type', media_type);
    if (year) params.set('year', String(year));
    try {
      const response = await fetch('/api/v1/search?' + params.toString(), { signal });
      if (!response.ok) {
        const body = await response.json().catch(() => ({}));
        throw new Error(body.error || response.statusText);
      }
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let buffer = '';
      while (true) {
        const { value, done: stream_done } = await reader.read();
        if (stream_done) break;
        buffer += decoder.decode(value, { stream: true });
        let sep;
        while ((sep = buffer.indexOf('\n\n')) !== -1) {
          handle_block(buffer.slice(0, sep));
          buffer = buffer.slice(sep + 2);
        }
      }
    } catch (err) {
      if (err.name !== 'AbortError') error = err.message;
    } finally {
      if (controller === null || !signal.aborted) {
        busy = false;
        controller = null;
      }
    }
  }

  function choose(item) {
    abort_pending();
    onselect?.({
      tmdb_id: item.tmdb_id || 0,
      imdb_id: item.imdb_id || '',
      media_type: item.media_type || media_type,
      title: item.title || '',
      matched_title: item.matched_title || '',
      year: item.year || 0,
      is_id: !!item.is_id,
    });
    open = false;
  }

  function close_dialog() {
    abort_pending();
    open = false;
  }

  function on_keydown(event) {
    if (open) {
      if (event.key === 'Escape') {
        event.preventDefault();
        close_dialog();
        return;
      }
      if (suggestions.length > 0) {
        if (event.key === 'ArrowDown') {
          event.preventDefault();
          highlight = (highlight + 1) % suggestions.length;
          return;
        }
        if (event.key === 'ArrowUp') {
          event.preventDefault();
          highlight = (highlight - 1 + suggestions.length) % suggestions.length;
          return;
        }
        if (event.key === 'Enter' && highlight >= 0 && suggestions[highlight]) {
          event.preventDefault();
          choose(suggestions[highlight]);
          return;
        }
      }
    }
    if (event.key === 'Enter' && !open) {
      event.preventDefault();
      search();
    }
  }

  onDestroy(abort_pending);
</script>

<div class="wrap">
  <div class="fields">
    <input
      class="query"
      bind:value={query}
      onkeydown={on_keydown}
      {placeholder}
      autocomplete="off"
    />
    <input
      class="year"
      type="text"
      bind:value={year}
      onkeydown={on_keydown}
      placeholder="Year"
      autocomplete="off"
    />
    <button type="button" onclick={search}>Search</button>
  </div>
  {#if error}<p class="note error">{error}</p>{/if}
</div>

{#if open}
  <div class="backdrop" onclick={(e) => { if (e.target === e.currentTarget) close_dialog(); }} role="presentation">
    <div class="dialog" role="dialog" aria-label="Search results" tabindex="-1">
      <div class="dialog-head">
        <strong>Matches for “{query.trim()}”</strong>
        <button type="button" onclick={close_dialog}>Close</button>
      </div>
      {#if busy}
        <p class="note">Searching… more results may arrive. Pick one now or wait for all.</p>
      {:else if suggestions.length === 0}
        <p class="note">No matches found.</p>
      {:else}
        <p class="note">All searches finished.</p>
      {/if}
      {#if error}<p class="note error">{error}</p>{/if}
      <ul class="list">
        {#each suggestions as item, i (suggestion_key(item))}
          <li>
            <button
              type="button"
              class={['option', i === highlight && 'active']}
              onmouseenter={() => (highlight = i)}
              onclick={() => choose(item)}
            >
              {#if item.poster_url}
                <img src={item.poster_url} alt="" loading="lazy" />
              {:else}
                <span class="ph"></span>
              {/if}
              <span class="meta">
                <strong>
                  {item.title}
                  {#if item.year}<span class="muted">({item.year})</span>{/if}
                </strong>
                <span class="muted">
                  {#if item.is_id}
                    Use directly
                  {:else}
                    {item.media_type === 'series' ? 'Series' : 'Movie'}
                    {#if item.matched_title && item.matched_title !== item.title}
                      · aka {item.matched_title}
                    {/if}
                    {#if item.vote_average > 0}· ★ {item.vote_average.toFixed(1)}{/if}
                  {/if}
                </span>
              </span>
            </button>
          </li>
        {/each}
      </ul>
    </div>
  </div>
{/if}

<style>
  .wrap {
    max-width: 26rem;
  }

  .fields {
    display: flex;
    gap: 0.5rem;
  }

  .query {
    flex: 1;
    min-width: 0;
  }

  .year {
    width: 4.5rem;
  }

  .backdrop {
    position: fixed;
    inset: 0;
    z-index: 100;
    display: flex;
    align-items: center;
    justify-content: center;
    background: rgba(0, 0, 0, 0.65);
  }

  .dialog {
    width: min(34rem, 92vw);
    max-height: 80vh;
    display: flex;
    flex-direction: column;
    padding: 1rem;
    background: var(--panel);
    border: 1px solid var(--border);
    border-radius: 10px;
    box-shadow: 0 10px 40px rgba(0, 0, 0, 0.5);
  }

  .dialog-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    margin-bottom: 0.5rem;
  }

  .list {
    margin: 0.5rem 0 0;
    padding: 0.25rem;
    list-style: none;
    overflow-y: auto;
    flex: 1;
  }

  .list li .option {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    width: 100%;
    padding: 0.35rem 0.5rem;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: var(--text);
    font-family: inherit;
    font-size: inherit;
    text-align: left;
    cursor: pointer;
  }

  .list li .option.active,
  .list li .option:hover {
    background: var(--panel-2);
  }

  .list img,
  .list .ph {
    width: 34px;
    height: 50px;
    border-radius: 4px;
    flex: none;
  }

  .list .ph {
    background: var(--panel-2);
    border: 1px solid var(--border);
  }

  .meta {
    display: flex;
    flex-direction: column;
    min-width: 0;
    font-size: 0.85rem;
  }

  .meta strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .muted {
    color: var(--muted);
  }

  .note {
    margin: 0.3rem 0 0;
    font-size: 0.8rem;
    color: var(--muted);
  }

  .note.error {
    color: var(--bad);
  }
</style>
