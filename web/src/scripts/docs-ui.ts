/*
 * docs-ui.ts — small progressive-enhancement helpers for the docs pages.
 *
 * Everything here is optional: with JavaScript turned off the page is still
 * fully readable. Each helper re-runs after an Astro view transition, because
 * the DOM is swapped on navigation — that is what the `astro:page-load` event
 * signals (it also fires once on the first load).
 */

/**
 * Give every code block's "Copy" button a click handler that copies the code
 * and briefly confirms. The code text is read straight from the rendered
 * block, so there is nothing to keep in sync.
 */
function wireCopyButtons(): void {
  const buttons = document.querySelectorAll<HTMLButtonElement>('.copybtn');

  for (const button of buttons) {
    if (button.dataset.wired) continue; // don't double-bind after a transition
    button.dataset.wired = 'true';

    button.addEventListener('click', async () => {
      const code = button.closest('.codecard')?.querySelector('.codehilite');
      if (!code) return;

      await navigator.clipboard.writeText((code as HTMLElement).innerText);

      const label = button.querySelector('span');
      if (!label) return;
      const original = label.textContent;
      label.textContent = 'Copied';
      button.classList.add('copied');
      setTimeout(() => {
        label.textContent = original;
        button.classList.remove('copied');
      }, 1400);
    });
  }
}

/**
 * Toggle light/dark and remember the choice. The no-flash default is set in a
 * tiny inline script in the document head (see Base.astro); this only handles
 * the button press.
 */
function wireThemeToggle(): void {
  const button = document.getElementById('theme-toggle');
  if (!button || button.dataset.wired) return;
  button.dataset.wired = 'true';

  button.addEventListener('click', () => {
    const root = document.documentElement;
    const currentlyLight =
      root.getAttribute('data-theme') === 'light' ||
      (!root.getAttribute('data-theme') &&
        matchMedia('(prefers-color-scheme: light)').matches);

    const next = currentlyLight ? 'dark' : 'light';
    root.setAttribute('data-theme', next);
    try {
      localStorage.setItem('viff-theme', next);
    } catch {
      /* private mode — the choice just won't persist */
    }
  });
}

/**
 * Highlight the table-of-contents link for the heading currently being read.
 * We pick the last heading whose top has scrolled above a line near the top of
 * the viewport; that stays correct between headings and at the very bottom of
 * the page, which a plain IntersectionObserver does not.
 */
// The scroll/resize listener persists on window across view transitions, so keep
// a handle and detach the previous page's before attaching the new one.
let tocListener: (() => void) | null = null;

function wireTableOfContents(): void {
  if (tocListener) {
    removeEventListener('scroll', tocListener);
    removeEventListener('resize', tocListener);
    tocListener = null;
  }

  const links = Array.from(document.querySelectorAll<HTMLAnchorElement>('.toc a'));
  if (links.length === 0) return;

  const headings = links
    .map((link) => document.getElementById(link.dataset.slug ?? ''))
    .filter((el): el is HTMLElement => el !== null);

  const markCurrent = () => {
    const line = 100; // px from the top of the viewport
    let current = headings[0];
    for (const heading of headings) {
      if (heading.getBoundingClientRect().top <= line) current = heading;
      else break;
    }
    for (const link of links) {
      link.classList.toggle('active', link.dataset.slug === current?.id);
    }
  };

  markCurrent();
  tocListener = markCurrent;
  // passive listeners: we only read layout, never block scrolling
  addEventListener('scroll', markCurrent, { passive: true });
  addEventListener('resize', markCurrent, { passive: true });
}

function init(): void {
  wireCopyButtons();
  wireThemeToggle();
  wireTableOfContents();
}

document.addEventListener('astro:page-load', init);
