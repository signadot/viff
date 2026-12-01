// A short animated terminal demo per doc page, keyed by route slug. Add an entry
// and the Doc layout renders it above that page's content (see layouts/Doc.astro).
export interface DemoLine { t: string; c?: 'p' | 'ok' | 'dim' | 'kw' }
export interface Demo { title: string; lines: DemoLine[] }

export const demos: Record<string, Demo> = {
  // "Use viff → Asking": a gate waits for a person, then is approved.
  asking: {
    title: 'viff question',
    lines: [
      { t: 'viff question', c: 'p' },
      { t: 'q-18   merge acme/app#42 → main    waiting on dana', c: 'dim' },
      { t: 'viff question approve q-18 --as dana', c: 'p' },
      { t: '✓ approved by dana · merge done', c: 'ok' },
    ],
  },
};
