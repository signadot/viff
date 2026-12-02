/*
 * search.ts — the docs search dialog.
 *
 * Opened by the top-bar search field or ⌘K / Ctrl-K. It fetches /search.json
 * (built in src/pages/search.json.ts) once, then filters titles and headings as
 * you type. Keyboard: ↑/↓ to move, Enter to open, Esc to close.
 */
import type { SearchDoc } from '../pages/search.json';

let indexPromise: Promise<SearchDoc[]> | null = null;
let matches: SearchDoc[] = [];
let selected = 0;

function loadIndex(): Promise<SearchDoc[]> {
  indexPromise ??= fetch('/search.json').then((response) => response.json() as Promise<SearchDoc[]>);
  return indexPromise;
}

function rank(docs: SearchDoc[], rawQuery: string): SearchDoc[] {
  const query = rawQuery.toLowerCase().trim();
  if (query === '') return [];

  const scored = docs
    .map((doc) => {
      const inTitle = doc.title.toLowerCase().includes(query);
      const inHeading = doc.headings.some((heading) => heading.toLowerCase().includes(query));
      const score = inTitle ? 2 : inHeading ? 1 : 0;
      return { doc, score };
    })
    .filter((entry) => entry.score > 0);

  scored.sort((a, b) => b.score - a.score || a.doc.title.localeCompare(b.doc.title));
  return scored.slice(0, 12).map((entry) => entry.doc);
}

function matchedHeading(doc: SearchDoc, query: string): string | undefined {
  const needle = query.toLowerCase().trim();
  return doc.headings.find((heading) => heading.toLowerCase().includes(needle));
}

function renderResults(list: HTMLElement, query: string): void {
  selected = 0;
  list.innerHTML = matches
    .map((doc, i) => {
      const crumb = matchedHeading(doc, query) ?? doc.url;
      return `<li role="option" aria-selected="${i === 0}"><a href="${doc.url}"><span class="r-title">${doc.title}</span><span class="r-crumb">${crumb}</span></a></li>`;
    })
    .join('');
}

function highlight(list: HTMLElement): void {
  const items = list.querySelectorAll<HTMLLIElement>('li');
  items.forEach((item, i) => item.setAttribute('aria-selected', String(i === selected)));
  items[selected]?.scrollIntoView({ block: 'nearest' });
}

// The dialog lives in Base.astro, so it (and the top-bar trigger) is re-created
// on every view transition. These query the DOM fresh so they work after a swap.
function getModal(): HTMLElement | null {
  return document.getElementById('search-modal');
}

function openSearch(): void {
  const modal = getModal();
  const input = document.getElementById('search-input') as HTMLInputElement | null;
  const results = document.getElementById('search-results');
  if (!modal || !input || !results) return;
  modal.hidden = false;
  input.value = '';
  matches = [];
  results.innerHTML = '';
  input.focus();
}

function closeSearch(): void {
  const modal = getModal();
  if (modal) modal.hidden = true;
}

function searchIsOpen(): boolean {
  const modal = getModal();
  return modal ? !modal.hidden : false;
}

let globalShortcutBound = false;

export function initSearch(): void {
  const modal = getModal();
  const input = document.getElementById('search-input') as HTMLInputElement | null;
  const results = document.getElementById('search-results');
  if (!modal || !input || !results) return;

  // Per-page bindings — these are fresh elements after each navigation.
  document.querySelectorAll('[data-search-open]').forEach((trigger) =>
    trigger.addEventListener('click', openSearch),
  );
  modal.querySelectorAll('[data-search-close]').forEach((closer) =>
    closer.addEventListener('click', closeSearch),
  );

  input.addEventListener('input', async () => {
    matches = rank(await loadIndex(), input.value);
    renderResults(results, input.value);
  });

  input.addEventListener('keydown', (event) => {
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      selected = Math.min(selected + 1, matches.length - 1);
      highlight(results);
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      selected = Math.max(selected - 1, 0);
      highlight(results);
    } else if (event.key === 'Enter') {
      const target = matches[selected];
      if (target) window.location.href = target.url;
    }
  });

  // The ⌘K / Esc shortcut is on the document, which survives view transitions,
  // so bind it only once.
  if (!globalShortcutBound) {
    globalShortcutBound = true;
    document.addEventListener('keydown', (event) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault();
        if (searchIsOpen()) closeSearch();
        else openSearch();
      } else if (event.key === 'Escape' && searchIsOpen()) {
        closeSearch();
      }
    });
  }
}
