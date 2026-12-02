// A short animated terminal demo per doc page, keyed by route slug. The Doc
// layout renders it above the page content. Commands mirror the real ones used
// on each page; output lines are illustrative.
export interface DemoLine { t: string; c?: 'p' | 'ok' | 'dim' | 'kw' }
export interface Demo { title: string; lines: DemoLine[] }

export const demos: Record<string, Demo> = {
  asking: {
    title: 'viff question',
    lines: [
      { t: 'viff question', c: 'p' },
      { t: 'q-18   merge github.acme.app.pr.42 → main    waiting on dana', c: 'dim' },
      { t: 'viff question approve q-18 --as dana@acme.com', c: 'p' },
      { t: '✓ approved by dana · merge done', c: 'ok' },
    ],
  },
  'perms-guide': {
    title: 'viff perms',
    lines: [
      { t: 'viff perms', c: 'p' },
      { t: 'acme/app   dana may approve · robin may merge', c: 'dim' },
      { t: 'viff task run fix-ci --as viff:groundskeeper', c: 'p' },
      { t: '✓ allowed · it acts under its own name', c: 'ok' },
    ],
  },
  control: {
    title: 'viff flow',
    lines: [
      { t: 'viff flow suspend github.acme.app.pr.42', c: 'p' },
      { t: '● held — the work pauses, nothing is lost', c: 'ok' },
      { t: 'viff flow resume github.acme.app.pr.42', c: 'p' },
      { t: '✓ resumed where it left off', c: 'ok' },
    ],
  },
  groundskeeper: {
    title: 'viff flow show',
    lines: [
      { t: 'viff flow show acme/app', c: 'p' },
      { t: 'groundskeeper · keeps the repo green', c: 'dim' },
      { t: '● push → checks failed · agent proposes a fix', c: 'kw' },
      { t: '✓ opened pull request #58', c: 'ok' },
    ],
  },
  'reference/tasks': {
    title: 'viff task',
    lines: [
      { t: 'viff task run fix-ci --on github.acme.app.pr.42', c: 'p' },
      { t: '→ checked out · made the checks pass · pushed', c: 'dim' },
      { t: 'viff task get fix-ci.a91', c: 'p' },
      { t: 'fix-ci.a91   done · checks green', c: 'ok' },
    ],
  },
  'reference/scopes': {
    title: 'viff data -scope',
    lines: [
      { t: "viff data -scope try acme pr 1 --put '{stage: open}'", c: 'p' },
      { t: "→ written in scope 'try' · baseline untouched", c: 'dim' },
      { t: 'viff watch -scope try', c: 'p' },
      { t: '● the rule fires in the scope only', c: 'ok' },
    ],
  },
  'reference/mcp': {
    title: 'viff mcp',
    lines: [
      { t: 'viff mcp', c: 'p' },
      { t: '→ serving viff to the agent over MCP', c: 'dim' },
      { t: '→ tools: data · charter · question · task', c: 'dim' },
      { t: '✓ agent approved q-18', c: 'ok' },
    ],
  },
};
