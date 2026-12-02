/*
 * mermaid.ts — render ```mermaid code blocks as diagrams.
 *
 * The markdown pipeline emits them as <pre class="mermaid"> with the raw
 * definition inside. Mermaid is large, so it is dynamically imported — the
 * chunk loads only on pages that actually have a diagram.
 */
export async function initMermaid(): Promise<void> {
  const blocks = Array.from(
    document.querySelectorAll<HTMLElement>('pre.mermaid:not([data-processed])'),
  );
  if (blocks.length === 0) return;

  const { default: mermaid } = await import('mermaid');

  // The site is dark-first: no data-theme (or 'dark') means dark.
  const isDark = document.documentElement.getAttribute('data-theme') !== 'light';

  mermaid.initialize({
    startOnLoad: false,
    theme: isDark ? 'dark' : 'neutral',
    securityLevel: 'loose', // definitions come from our own docs
    fontFamily: "'Inter Variable', system-ui, sans-serif",
  });

  await mermaid.run({ nodes: blocks });
}
