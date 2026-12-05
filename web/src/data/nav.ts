// Navigation model: top-level TABS (shown as a row under the top bar), each with
// its own sidebar SECTIONS. The active tab is the one containing the current page;
// the sidebar then shows only that tab's sections — the Blacksmith layout.
export type NavItem = { label: string; slug: string; icon: string };
export type NavSection = { title: string; items: NavItem[] };
export type Tab = { id: string; label: string; icon: string; sections: NavSection[] };

export const tabs: Tab[] = [
  {
    id: 'concepts',
    label: 'Concepts',
    icon: 'info',
    sections: [
      {
        title: 'Start here',
        items: [
          { label: 'What viff is', slug: 'concepts', icon: 'info' },
          { label: 'Comparison', slug: 'comparison', icon: 'scale' },
          { label: 'Docker Sandboxes', slug: 'docker-sandboxes', icon: 'box' },
        ],
      },
      {
        title: 'Using viff',
        items: [
          { label: 'Asking', slug: 'asking', icon: 'message' },
          { label: 'Permissions', slug: 'perms-guide', icon: 'lock' },
          { label: 'Control', slug: 'control', icon: 'sliders' },
          { label: 'Groundskeeper', slug: 'groundskeeper', icon: 'leaf' },
        ],
      },
    ],
  },
  {
    id: 'tutorial',
    label: 'Tutorial',
    icon: 'play',
    sections: [
      {
        title: 'Tutorial',
        items: [
          { label: 'Overview', slug: 'tutorial', icon: 'play' },
          { label: 'Data', slug: 'tutorial/data', icon: 'database' },
          { label: 'Questions', slug: 'tutorial/questions', icon: 'help' },
          { label: 'Tasks', slug: 'tutorial/tasks', icon: 'check' },
          { label: 'Charters', slug: 'tutorial/charters', icon: 'file' },
          { label: 'Charters, part 2', slug: 'tutorial/charters-2', icon: 'file' },
        ],
      },
    ],
  },
  {
    id: 'systems',
    label: 'Systems',
    icon: 'grid',
    sections: [
      {
        title: 'Systems',
        items: [
          { label: 'Overview', slug: 'systems', icon: 'grid' },
          { label: 'git', slug: 'systems/git', icon: 'branch' },
          { label: 'git-issue', slug: 'systems/git-issue', icon: 'dot' },
          { label: 'github', slug: 'systems/github', icon: 'github' },
          { label: 'github-issue', slug: 'systems/github-issue', icon: 'dot' },
          { label: 'linear-issue', slug: 'systems/linear-issue', icon: 'dot' },
          { label: 'slack', slug: 'systems/slack', icon: 'hash' },
          { label: 'secret', slug: 'systems/secret', icon: 'key' },
          { label: 'mcp', slug: 'systems/mcp', icon: 'plug' },
          { label: 'pkg', slug: 'systems/pkg', icon: 'package' },
          { label: 'question', slug: 'systems/question', icon: 'help' },
          { label: 'viff', slug: 'systems/viff', icon: 'server' },
          { label: 'inside a run', slug: 'systems/inside', icon: 'box' },
        ],
      },
    ],
  },
  {
    id: 'reference',
    label: 'Reference',
    icon: 'book',
    sections: [
      {
        title: 'Reference',
        items: [
          { label: 'Overview', slug: 'reference', icon: 'grid' },
          { label: 'Charter model', slug: 'trigger-model', icon: 'file' },
          { label: 'Tasks', slug: 'reference/tasks', icon: 'terminal' },
          { label: 'Scopes', slug: 'reference/scopes', icon: 'layers' },
          { label: 'MCP', slug: 'reference/mcp', icon: 'plug' },
          { label: 'Glossary', slug: 'glossary', icon: 'book' },
          { label: 'Permissions', slug: 'perms', icon: 'lock' },
        ],
      },
    ],
  },
];

import { getCollection } from 'astro:content';

function articleLabel(id: string, body?: string): string {
  const segment = id.split('/').pop() ?? id;
  if (segment.toLowerCase() === 'readme') return 'Overview';
  // an article's own title, where it has one: the file name is a slug, not a headline
  const h1 = body?.match(/^#\s+(.+)$/m)?.[1]?.trim();
  if (h1) return h1;
  const words = segment.replace(/-/g, ' ');
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/**
 * The full tab list, including an Articles tab generated from docs/articles so
 * it tracks that directory — add a file there and it appears, no nav edit.
 */
export async function getTabs(): Promise<Tab[]> {
  const entries = await getCollection('docs');
  const articles = entries
    .filter((e) => e.id.toLowerCase().startsWith('articles/'))
    .sort((a, b) => {
      const ar = a.id.toLowerCase().endsWith('/readme');
      const br = b.id.toLowerCase().endsWith('/readme');
      if (ar !== br) return ar ? -1 : 1; // the section index first
      return a.id.localeCompare(b.id);
    })
    .map((e) => ({ label: articleLabel(e.id, e.body), slug: e.id.replace(/\/readme$/i, ''), icon: 'file' }));

  if (articles.length === 0) return tabs;
  return [...tabs, { id: 'articles', label: 'Articles', icon: 'book', sections: [{ title: 'Articles', items: articles }] }];
}

/** The tab that owns a path (active tab + which sidebar to show). */
export function findActiveTab(all: Tab[], pathname: string): Tab {
  const current = pathname.replace(/\/$/, '');
  return all.find((t) => t.sections.some((s) => s.items.some((i) => `/${i.slug}` === current))) ?? all[0];
}

/** Every linkable page across the tabs, in order — used for prev/next. */
export function flatten(all: Tab[]): NavItem[] {
  return all.flatMap((t) => t.sections.flatMap((s) => s.items));
}
