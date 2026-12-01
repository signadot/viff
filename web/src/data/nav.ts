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

/** Every linkable page, in order — used for prev/next. */
export const flatNav: NavItem[] = tabs.flatMap((t) => t.sections.flatMap((s) => s.items));

/** The tab that owns a path (for the active tab + which sidebar to show). */
export function activeTab(pathname: string): Tab {
  const current = pathname.replace(/\/$/, '');
  return (
    tabs.find((t) => t.sections.some((s) => s.items.some((i) => `/${i.slug}` === current))) ??
    tabs[0]
  );
}
