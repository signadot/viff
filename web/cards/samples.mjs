// Cards to look at, and to test with: a release as it goes.
const el = (type, props = {}, children = []) => ({ type, props, children });

const steps = (at) => {
  const all = [['Freeze staging', 'Auto-sync is off'], ['Run the tests', '412 passed in 3m 10s', 'https://github.com/example/tally/actions'], ['Tag v1.2.0', 'Pull request opened', 'https://github.com/example/tally/pulls'], ['Deploy to production', '3 of 3 pods are ready'], ['Confirm it works'], ['Write the release notes']];
  return Object.fromEntries([['steps', el('Steps', { title: 'Releasing v1.2.0' }, all.map((_, i) => `s${i}`))],
    ...all.map(([title, note, url], i) => [`s${i}`, el('Step', { title, status: i < at ? 'done' : i === at ? 'running' : 'waiting', ...(i < at && note && { note }), ...(i < at && url && { url }) })])]);
};

export const samples = {
  'The question, before a release': { root: 'c', elements: {
    c: el('Card', { title: 'Tally v1.2.0 is ready to ship', subtitle: '3 changes since v1.1.0' }, ['warn', 'stats', 'size', 'more']),
    warn: el('Callout', { tone: 'warn', title: 'One thing is removed', text: '`GET /v1/count` is gone. Check that nobody still calls it.' }),
    stats: el('Stats', {}, ['tests', 'risk', 'commits']),
    tests: el('Stat', { label: 'Tests', value: '412 passed', tone: 'good' }),
    risk: el('Stat', { label: 'Risk', value: 'Medium', tone: 'warn' }),
    commits: el('Stat', { label: 'Changes', value: '3' }),
    size: el('Chart', { title: 'Lines changed', chart: { type: 'bar', categories: ['Batch count', 'Rate limit', 'Remove v1'], series: [{ name: 'Lines', values: [184, 67, 121] }] } }),
    more: el('Panel', { title: 'What changed', subtitle: '3 changes', collapsed: true }, ['table']),
    table: el('Table', { headers: ['Change', 'Who notices'], rows: [['Count many things in one call', 'API users'], ['429 with Retry-After', 'Heavy users'], ['GET /v1/count removed', 'Anyone on v1']] }),
  } },
  'While it is deploying': { root: 'c', elements: { c: el('Card', { title: 'Tally v1.2.0' }, ['steps']), ...steps(3) } },
  'Once it is out': { root: 'c', elements: {
    c: el('Card', { title: 'Tally v1.2.0 is out' }, ['ok', 'stats', 'steps', 'notes']),
    ok: el('Callout', { tone: 'good', text: 'Production is healthy, and staging syncs again.' }),
    stats: el('Stats', {}, ['took', 'pods', 'health']),
    took: el('Stat', { label: 'Took', value: '18 min' }), pods: el('Stat', { label: 'Pods', value: '3 of 3' }), health: el('Stat', { label: 'Health', value: 'Healthy', tone: 'good' }),
    ...steps(6),
    notes: el('Panel', { title: 'Release notes', collapsed: true }, ['n']),
    n: el('Text', { content: '**Added** — count many things in one call.\n**Changed** — a client over its limit gets 429 with `Retry-After`.\n**Removed** — `GET /v1/count`.' }),
  } },
  'When it goes wrong': { root: 'c', elements: {
    c: el('Card', { title: 'Tally v1.2.0 has a problem' }, ['bad', 'steps', 'errs']),
    bad: el('Callout', { tone: 'bad', title: 'Production is Degraded', text: 'Errors began two minutes after the deploy.' }),
    steps: el('Steps', { title: 'Releasing v1.2.0' }, ['a', 'b', 'd']),
    a: el('Step', { title: 'Run the tests', status: 'done' }), b: el('Step', { title: 'Tag v1.2.0', status: 'done' }), d: el('Step', { title: 'Deploy to production', status: 'failed', note: '1 of 3 pods is ready' }),
    errs: el('Chart', { title: 'Errors a minute', chart: { type: 'line', categories: ['10:00', '10:02', '10:04', '10:06'], series: [{ name: 'Errors', values: [1, 2, 48, 73] }] } }),
  } },
};
