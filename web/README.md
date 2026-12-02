# viff.dev — the docs site

An [Astro](https://astro.build) site that renders the Markdown in `../docs` **in place**
(no copying — `docs/*.md` is the single source) and highlights code with the repo's pinned
`pygments-tony` lexer, so highlighting matches everywhere.

## Develop

```sh
cd web
pip install -r requirements.txt          # pygments + pygments-tony (once)
PYGMENTS_PY=$(command -v python3) npm run dev
# build:  PYGMENTS_PY=$(command -v python3) npm run build   → web/dist
```

The build shells out to `python3` for code blocks; `PYGMENTS_PY` points at the interpreter that
has those packages. Netlify does the same (see `../netlify.toml`).

## Add a docs page

1. Write the Markdown under `../docs` (e.g. `docs/systems/newthing.md`). It is the content.
2. Add it to the sidebar in **`src/data/nav.ts`** — one line in the right tab's section:

   ```ts
   { label: 'New thing', slug: 'systems/newthing', icon: 'box' },
   ```

That's it. The route is built automatically (`src/pages/[...slug].astro`), a section's
`README.md` becomes the bare section path (`systems/README` → `/systems`), and internal
`.md` links are rewritten to clean routes at build.

> **Articles are automatic.** Drop a file in `docs/articles/` and it appears under the
> **Articles** tab with no nav edit — that tab is generated from the directory
> (`getTabs()` in `src/data/nav.ts`).

## Other common edits

| Want to… | Edit | How |
|---|---|---|
| add a top-level **tab** | `src/data/nav.ts` | add a `Tab` with `{ id, label, icon, sections }` |
| add an **icon** | `src/components/Icon.astro` | add one entry to the `ICONS` map, then use its name |
| add a page **demo** (animated terminal) | `src/data/demos.ts` | key it by the page's slug: `{ title, lines: [{ t, c }] }` |
| theme colours / spacing | `src/styles/global.css` | all tokens are at the top (`--ground`, `--brand`, …) |
| the landing | `src/pages/index.astro` + `src/styles/home.css` | hero, feed, gates, loop, systems, CTA |

## Layout

```
web/
  src/
    pages/
      index.astro         the landing
      [...slug].astro     every docs page, from the ../docs collection
    layouts/
      Base.astro          <head>, fonts, theme, view transitions
      Doc.astro           sidebar + content + table of contents
    components/           Navbar, Sidebar, Toc, Icon, Demo
    data/
      nav.ts              tabs → sections → items (+ the generated Articles tab)
      demos.ts            per-page animated terminal demos
    scripts/
      docs-ui.ts          copy buttons, theme toggle, TOC highlight
      home.ts             landing: signal mesh, live feed, reveal-on-scroll
    styles/
      global.css          tokens + prose + code cards
      home.css            landing only
  scripts/highlight.py    Pygments bridge (tony highlighting)
  scripts/og-template.html  source for the social share image
  content.config.ts       which docs pages are published
```

Everything is self-contained — no external fonts or scripts at runtime.

## SEO & social

`Base.astro` emits the canonical URL, Open Graph and Twitter card tags, and a
`theme-color`; the homepage adds JSON-LD (`WebSite` + `SoftwareApplication`).
Per-page descriptions come from each doc's first paragraph (`lib/excerpt.ts`).
`@astrojs/sitemap` writes `sitemap-index.xml` at build; `public/robots.txt`
points crawlers at it.

### Social / OG image

The share card is `public/og.png` (1200×630), rendered from
`scripts/og-template.html`. To update it, edit the template, then regenerate
with a headless Chrome:

```sh
chrome --headless --force-device-scale-factor=2 --window-size=1200,630 \
  --default-background-color=00000000 \
  --screenshot=og@2x.png scripts/og-template.html
sips -z 630 1200 og@2x.png --out public/og.png   # downscale the 2x for crisp text
```
