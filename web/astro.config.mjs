import { defineConfig } from 'astro/config';
import react from '@astrojs/react';
import sitemap from '@astrojs/sitemap';
import rehypeSlug from 'rehype-slug';
import rehypeAutolinkHeadings from 'rehype-autolink-headings';
import { visit } from 'unist-util-visit';
import { fromHtml } from 'hast-util-from-html';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { readFileSync } from 'node:fs';
import path from 'node:path';

const PYTHON = process.env.PYGMENTS_PY || 'python3';
const HL = fileURLToPath(new URL('./scripts/highlight.py', import.meta.url));
const DOCS = fileURLToPath(new URL('../docs', import.meta.url));
const SYSTEMS = JSON.parse(readFileSync(new URL('../docs/_data/systems.json', import.meta.url), 'utf8'));

// ---- excluded (repository-only) pages: links to these go to GitHub ----
// Repository-only directories — links to pages here go to GitHub. Articles are
// published (they have an Articles tab), so they are NOT excluded.
const EX_DIRS = ['design/', 'platform/', 'overrides/', 'reference/examples/'];
const EX_FILES = new Set([
  'platform.md','repository.md','seams.md','io.md','runners.md','task-control.md',
  'attached-resolvers.md','change-events.md','cycle-throttle.md','external-tasks.md',
  'deployment-and-steering.md','reference/up.md','reference/runners.md','reference/resolvers.md',
  'reference/io.md','reference/iod.md','reference/runnerd.md','reference/store.md',
]);
const isExcluded = (rel) => EX_DIRS.some((d) => rel.startsWith(d)) || EX_FILES.has(rel);
const SYS_ALIAS = { agent: 'inside', commands: 'inside', files: 'inside', network: 'inside' };

// ---- rewrite internal .md links to clean routes (excluded -> GitHub) ----
function remarkInternalLinks() {
  return (tree, file) => {
    const srcRel = path.relative(DOCS, file.path);
    const srcDir = path.dirname(srcRel);
    visit(tree, 'link', (node) => {
      const url = node.url || '';
      if (/^[a-z]+:/i.test(url) || url.startsWith('/') || url.startsWith('#') || url === '') return;
      const hashIdx = url.indexOf('#');
      const p = hashIdx >= 0 ? url.slice(0, hashIdx) : url;
      const hash = hashIdx >= 0 ? url.slice(hashIdx) : '';
      if (!p.endsWith('.md')) return;
      const targetRel = path.normalize(path.join(srcDir, p)).split(path.sep).join('/');
      if (isExcluded(targetRel)) {
        node.url = 'https://github.com/signadot/viff/blob/main/docs/' + targetRel + hash;
        return;
      }
      let route = targetRel.replace(/\.md$/, '').replace(/(^|\/)readme$/i, '$1').replace(/\/$/, '');
      node.url = '/' + route + hash;
    });
  };
}

// ---- render the generated systems table where the marker appears ----
function remarkSystemsTable() {
  return (tree) => {
    visit(tree, 'html', (node) => {
      if (!node.value || !node.value.includes('gen:systems-table')) return;
      const rows = SYSTEMS.systems.map((s) => {
        const page = SYS_ALIAS[s.name] || s.name;
        const verbs = s.verbs.map((v) => '<code>' + v.name + '</code>').join(', ') || '&mdash;';
        return '<tr><td><a href="/systems/' + page + '"><code>' + s.name + '</code></a></td><td>' + verbs + '</td></tr>';
      }).join('');
      node.value = '<table><thead><tr><th>System</th><th>Verbs</th></tr></thead><tbody>' + rows + '</tbody></table>';
    });
  };
}

function rehypePygments() {
  return (tree) => {
    const jobs = [];
    visit(tree, 'element', (node, index, parent) => {
      if (node.tagName !== 'pre' || !parent || typeof index !== 'number') return;
      const code = node.children.find((c) => c.type === 'element' && c.tagName === 'code');
      if (code) jobs.push({ parent, index, code });
    });
    for (const { parent, index, code } of jobs.reverse()) {
      const classes = code.properties?.className || [];
      const lc = classes.find((c) => typeof c === 'string' && c.startsWith('language-'));
      const lang = lc ? lc.slice('language-'.length) : 'text';
      const text = code.children.filter((c) => c.type === 'text').map((c) => c.value).join('');
      if (lang === 'mermaid') {
        const frag = fromHtml('<pre class="mermaid">' + text.replace(/</g, '&lt;') + '</pre>', { fragment: true });
        parent.children.splice(index, 1, ...frag.children);
        continue;
      }
      let html;
      try { html = execFileSync(PYTHON, [HL, lang], { input: text, maxBuffer: 1e7 }).toString(); }
      catch (e) { console.error('pygments failed for', lang, e.message); continue; }
      const label = lang === 'text' ? '' : '<span class="codelang">' + lang + '</span>';
      const card = '<figure class="codecard"><figcaption class="codebar">' + label + '<button class="copybtn" type="button" aria-label="Copy code"><span>Copy</span></button></figcaption>' + html + '</figure>';
      const frag = fromHtml(card, { fragment: true });
      parent.children.splice(index, 1, ...frag.children);
    }
  };
}

// Canonical origin for absolute URLs (canonical links, sitemap, og:image).
// Production is always viff.dev; Netlify deploy previews / branch deploys use
// their own URL so social images resolve on the preview, not on the live site.
// (Netlify sets CONTEXT and DEPLOY_PRIME_URL during the build.)
const SITE =
  process.env.CONTEXT === 'production'
    ? 'https://viff.dev'
    : process.env.DEPLOY_PRIME_URL || 'https://viff.dev';

export default defineConfig({
  site: SITE,
  integrations: [react(), sitemap()],
  prefetch: { prefetchAll: true },
  // The landing's charter card and terminal are plain <div>s with white-space:pre,
  // so keep their literal newlines instead of collapsing them.
  compressHTML: false,
  markdown: {
    syntaxHighlight: false,
    gfm: true,
    remarkPlugins: [remarkInternalLinks, remarkSystemsTable],
    rehypePlugins: [
      rehypePygments,
      rehypeSlug,
      [rehypeAutolinkHeadings, { behavior: 'append', properties: { className: ['hanchor'], ariaHidden: 'true', tabIndex: -1 }, content: { type: 'text', value: '#' } }],
    ],
  },
});
