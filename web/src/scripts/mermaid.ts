/*
 * mermaid.ts — render ```mermaid code blocks as diagrams, themed to match viff.
 *
 * The markdown pipeline emits them as <pre class="mermaid"> with the raw
 * definition inside. Mermaid is large, so it is dynamically imported — the
 * chunk loads only on pages that actually have a diagram.
 */

// Node/edge colours per theme, matching the site's cards and palette. Mermaid
// inlines these into the SVG, so they are concrete values, not CSS variables.
const DARK_THEME = {
  background: 'transparent',
  mainBkg: '#18242F',
  primaryColor: '#18242F',
  primaryBorderColor: '#33475a',
  primaryTextColor: '#EAF0F6',
  secondaryColor: '#0E1821',
  tertiaryColor: '#0E1821',
  nodeBorder: '#33475a',
  nodeTextColor: '#cdd7e1',
  lineColor: '#64748b',
  textColor: '#cdd7e1',
  titleColor: '#EAF0F6',
  clusterBkg: 'rgba(14,24,33,.6)',
  clusterBorder: '#2a3a49',
  edgeLabelBackground: '#111A24',
};

const LIGHT_THEME = {
  background: 'transparent',
  mainBkg: '#ECF0F5',
  primaryColor: '#ECF0F5',
  primaryBorderColor: '#c4cfdb',
  primaryTextColor: '#0F1C28',
  secondaryColor: '#F6F8FB',
  tertiaryColor: '#F6F8FB',
  nodeBorder: '#c4cfdb',
  nodeTextColor: '#1F2D3A',
  lineColor: '#8392a3',
  textColor: '#1F2D3A',
  titleColor: '#0F1C28',
  clusterBkg: 'rgba(246,248,251,.7)',
  clusterBorder: '#d7dee7',
  edgeLabelBackground: '#FFFFFF',
};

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
    theme: 'base',
    securityLevel: 'loose', // definitions come from our own docs
    fontFamily: "'Inter Variable', system-ui, sans-serif",
    themeVariables: {
      fontFamily: "'Inter Variable', system-ui, sans-serif",
      fontSize: '15px',
      ...(isDark ? DARK_THEME : LIGHT_THEME),
    },
  });

  await mermaid.run({ nodes: blocks });
}
