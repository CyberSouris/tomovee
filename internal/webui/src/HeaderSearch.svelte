<script>
  import { onDestroy, onMount } from 'svelte';

  let { onbrowse } = $props();

  let query = $state('');
  let suggestions = $state([]);
  let open = $state(false);
  let loading = $state(false);
  let highlight = $state(-1);
  let container;
  let timer = null;
  let controller = null;

  function abort_pending() {
    if (timer) {
      clearTimeout(timer);
      timer = null;
    }
    if (controller) {
      controller.abort();
      controller = null;
    }
    loading = false;
  }

  async function fetch_suggestions(q) {
    abort_pending();
    controller = new AbortController();
    const signal = controller.signal;
    loading = true;
    try {
      const response = await fetch('/api/v1/library-search?q=' + encodeURIComponent(q), { signal });
      if (!response.ok) throw new Error(response.statusText);
      const data = await response.json();
      if (signal.aborted) return;
      suggestions = data.suggestions || [];
      open = true;
      highlight = -1;
    } catch (err) {
      if (err.name !== 'AbortError') {
        suggestions = [];
        open = false;
      }
    } finally {
      if (!signal.aborted) {
        loading = false;
        controller = null;
      }
    }
  }

  function on_input() {
    abort_pending();
    const q = query.trim();
    if (q.length < 2) {
      suggestions = [];
      open = false;
      return;
    }
    loading = true;
    timer = setTimeout(() => fetch_suggestions(q), 150);
  }

  function choose(item) {
    abort_pending();
    open = false;
    query = '';
    if (item.catalog_entry_id) {
      window.location.hash = '#/title/' + item.catalog_entry_id;
    } else {
      window.location.hash = '#/unmatched';
    }
  }

  function on_keydown(event) {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      if (!open || !suggestions.length) return;
      const step = event.key === 'ArrowDown' ? 1 : -1;
      highlight = (highlight + step + suggestions.length) % suggestions.length;
    } else if (event.key === 'Enter') {
      event.preventDefault();
      if (open && highlight >= 0 && suggestions[highlight]) {
        choose(suggestions[highlight]);
        return;
      }
      const q = query.trim();
      abort_pending();
      open = false;
      if (q) onbrowse?.(q);
    } else if (event.key === 'Escape') {
      abort_pending();
      open = false;
    }
  }

  onMount(() => {
    const on_pointer = (e) => {
      if (container && !container.contains(e.target)) open = false;
    };
    window.addEventListener('pointerdown', on_pointer);
    return () => window.removeEventListener('pointerdown', on_pointer);
  });

  onDestroy(abort_pending);
</script>

<div class="header-search" bind:this={container}>
  <input
    class="header-search-input"
    type="search"
    placeholder="Search your library…"
    aria-label="Search your library"
    autocomplete="off"
    bind:value={query}
    oninput={on_input}
    onkeydown={on_keydown}
    onfocus={() => {
      if (suggestions.length) open = true;
    }}
  />
  {#if loading}
    <span class="header-search-loading" aria-hidden="true">…</span>
  {/if}
  {#if open}
    <div class="header-search-menu" role="listbox" aria-label="Library suggestions">
      {#each suggestions as item, i (item.kind + ':' + item.catalog_entry_id + ':' + item.file_path + ':' + item.match)}
        <button
          type="button"
          role="option"
          aria-selected={i === highlight}
          class={{ suggestion: true, highlighted: i === highlight }}
          onclick={() => choose(item)}
          onmouseenter={() => (highlight = i)}
        >
          <span class="suggestion-main">
            <span class="suggestion-title">{item.title}</span>
            {#if item.release_year}
              <span class="suggestion-year">{item.release_year}</span>
            {/if}
          </span>
          <span class="suggestion-meta">
            {#if item.kind === 'aka'}
              aka: {item.match}
            {:else if item.kind === 'filename'}
              file: {item.match}
            {:else}
              {item.media_type || 'title'}
            {/if}
          </span>
        </button>
      {:else}
        <div class="suggestion-empty">No matches in your library</div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .header-search {
    position: relative;
    margin-left: auto;
    width: min(340px, 34vw);
  }

  .header-search-input {
    width: 100%;
    padding-right: 1.8rem;
  }

  .header-search-loading {
    position: absolute;
    right: 0.65rem;
    top: 50%;
    transform: translateY(-50%);
    color: var(--muted);
    pointer-events: none;
  }

  .header-search-menu {
    position: absolute;
    top: calc(100% + 0.35rem);
    right: 0;
    left: 0;
    max-height: 380px;
    overflow-y: auto;
    background: var(--panel);
    border: 1px solid var(--border);
    border-radius: 8px;
    box-shadow: 0 8px 28px rgba(0, 0, 0, 0.5);
    z-index: 90;
  }

  .suggestion {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    width: 100%;
    background: transparent;
    color: var(--text);
    border: 0;
    border-bottom: 1px solid var(--border);
    border-radius: 0;
    padding: 0.55rem 0.75rem;
    text-align: left;
    font-size: 0.88rem;
  }

  .suggestion:last-child {
    border-bottom: 0;
  }

  .suggestion:hover,
  .suggestion.highlighted {
    background: var(--panel-2);
  }

  .suggestion-main {
    display: flex;
    align-items: baseline;
    gap: 0.5rem;
  }

  .suggestion-title {
    font-weight: 600;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .suggestion-year,
  .suggestion-meta {
    color: var(--muted);
    font-size: 0.78rem;
    font-weight: 400;
  }

  .suggestion-meta {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .suggestion-empty {
    padding: 0.75rem;
    color: var(--muted);
    font-size: 0.85rem;
  }
</style>
