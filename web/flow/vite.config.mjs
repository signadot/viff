// The page `viff view` serves, as one file it can embed: everything is written into the HTML, the
// licences of what is bundled included. `make flow-page` says where it goes.
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// A package published without its licence, and one from the same repository that has it.
const UNDER = { 'react-compiler-runtime': 'react' };

/** The licence of every package with a module in the bundle, by package. */
function licences(modules) {
  const out = new Map();
  const about = (dir) => JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'));
  for (const id of modules) {
    let dir = dirname(id.replace(/^\0/, '').replace(/\?.*$/, ''));
    if (!dir.includes('/node_modules/')) continue;
    while (!existsSync(join(dir, 'package.json')) || !about(dir).version) dir = dirname(dir);
    const { name, version, license } = about(dir);
    if (UNDER[name]) dir = join(import.meta.dirname, '../node_modules', UNDER[name]);
    const file = readdirSync(dir).find((f) => /^(licen[cs]e|copying)/i.test(f));
    if (!file) throw new Error(`${name} has no licence file to pass on`);
    out.set(name, `${name} ${version} (${license})\n\n${readFileSync(join(dir, file), 'utf8').trim()}`);
  }
  return [...out.keys()].sort().map((k) => out.get(k)).join(`\n\n${'='.repeat(80)}\n\n`);
}

const oneFile = {
  name: 'one-file',
  enforce: 'post',
  generateBundle(_, bundle) {
    const html = bundle['index.html'];
    for (const [name, f] of Object.entries(bundle)) {
      if (f === html) continue;
      if (f.type === 'chunk') {
        html.source = html.source.replace(new RegExp(`<script[^>]*${name}[^>]*></script>`), '');
        const code = f.code.replaceAll('</script', '<\\/script');
        html.source = html.source.replace('</body>', () => `<script type="module">${code}</script></body>`);
      } else {
        html.source = html.source.replace(new RegExp(`<link[^>]*${name}[^>]*>`), () => `<style>${f.source}</style>`);
      }
      delete bundle[name];
    }
    // A font is no module of the bundle: the style sheet names its file.
    const css = readFileSync(join(import.meta.dirname, 'flow.css'), 'utf8');
    const fonts = [...css.matchAll(/url\('(@[^']+)'\)/g)].map((m) => join(import.meta.dirname, '../node_modules', m[1]));
    const text = licences([...this.getModuleIds(), ...fonts]).replaceAll('--', '- -');
    html.source = `${html.source.trimEnd()}\n<!-- This page holds the packages below, under their own licences.\n\n${text}\n-->\n`;
  },
};

export default defineConfig({
  root: import.meta.dirname,
  base: './',
  plugins: [react(), oneFile],
  build: { modulePreload: false, assetsInlineLimit: 1 << 20 },
  server: { proxy: { '/view': 'http://127.0.0.1:9799' } },
});
