// The docs sidebar. Slugs match the routes [...slug].astro builds: a section's
// README becomes the bare section path (systems/README -> /systems).
export type NavItem = { label: string; slug: string };
export type NavSection = { title: string; items: NavItem[] };

export const nav: NavSection[] = [
  {
    title: 'Start here',
    items: [
      { label: 'What viff is', slug: 'concepts' },
      { label: 'Comparison', slug: 'comparison' },
    ],
  },
  {
    title: 'Tutorial',
    items: [
      { label: 'Overview', slug: 'tutorial' },
      { label: 'Data', slug: 'tutorial/data' },
      { label: 'Questions', slug: 'tutorial/questions' },
      { label: 'Tasks', slug: 'tutorial/tasks' },
      { label: 'Charters', slug: 'tutorial/charters' },
      { label: 'Charters, part 2', slug: 'tutorial/charters-2' },
    ],
  },
  {
    title: 'Use viff',
    items: [
      { label: 'Tasks', slug: 'reference/tasks' },
      { label: 'Asking', slug: 'asking' },
      { label: 'Permissions', slug: 'perms-guide' },
      { label: 'Scopes', slug: 'reference/scopes' },
      { label: 'MCP', slug: 'reference/mcp' },
      { label: 'Control', slug: 'control' },
      { label: 'Groundskeeper', slug: 'groundskeeper' },
    ],
  },
  {
    title: 'Systems',
    items: [
      { label: 'Overview', slug: 'systems' },
      { label: 'git', slug: 'systems/git' },
      { label: 'git-issue', slug: 'systems/git-issue' },
      { label: 'github', slug: 'systems/github' },
      { label: 'github-issue', slug: 'systems/github-issue' },
      { label: 'linear-issue', slug: 'systems/linear-issue' },
      { label: 'slack', slug: 'systems/slack' },
      { label: 'secret', slug: 'systems/secret' },
      { label: 'mcp', slug: 'systems/mcp' },
      { label: 'pkg', slug: 'systems/pkg' },
      { label: 'question', slug: 'systems/question' },
      { label: 'viff', slug: 'systems/viff' },
      { label: 'inside a run', slug: 'systems/inside' },
    ],
  },
  {
    title: 'Reference',
    items: [
      { label: 'Overview', slug: 'reference' },
      { label: 'Charter model', slug: 'trigger-model' },
      { label: 'Glossary', slug: 'glossary' },
      { label: 'Permissions', slug: 'perms' },
    ],
  },
];

export const flatNav: NavItem[] = nav.flatMap((s) => s.items);
