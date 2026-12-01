// The docs sidebar. Each item has an icon name (rendered by components/Icon.astro)
// and a slug matching the routes [...slug].astro builds — a section's README
// becomes the bare section path (systems/README -> /systems).
export type NavItem = { label: string; slug: string; icon: string };
export type NavSection = { title: string; items: NavItem[] };

export const nav: NavSection[] = [
  {
    title: 'Start here',
    items: [
      { label: 'What viff is', slug: 'concepts', icon: 'info' },
      { label: 'Comparison', slug: 'comparison', icon: 'scale' },
    ],
  },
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
  {
    title: 'Use viff',
    items: [
      { label: 'Tasks', slug: 'reference/tasks', icon: 'terminal' },
      { label: 'Asking', slug: 'asking', icon: 'message' },
      { label: 'Permissions', slug: 'perms-guide', icon: 'lock' },
      { label: 'Scopes', slug: 'reference/scopes', icon: 'layers' },
      { label: 'MCP', slug: 'reference/mcp', icon: 'plug' },
      { label: 'Control', slug: 'control', icon: 'sliders' },
      { label: 'Groundskeeper', slug: 'groundskeeper', icon: 'leaf' },
    ],
  },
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
  {
    title: 'Reference',
    items: [
      { label: 'Overview', slug: 'reference', icon: 'grid' },
      { label: 'Charter model', slug: 'trigger-model', icon: 'file' },
      { label: 'Glossary', slug: 'glossary', icon: 'book' },
      { label: 'Permissions', slug: 'perms', icon: 'lock' },
    ],
  },
];

export const flatNav: NavItem[] = nav.flatMap((s) => s.items);
