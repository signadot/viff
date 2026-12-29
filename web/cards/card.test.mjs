import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import { BadCard, parts, plainly, prompt, slack } from './card.mjs';
import { samples } from './samples.mjs';
import { links, server } from './server.mjs';

const el = (type, props = {}, children = []) => ({ type, props, children });
const card = (elements) => ({ root: 'c', elements: { c: el('Card', { title: 'Release v1.2.0' }, Object.keys(elements)), ...elements } });

const only = (kids, elements) => ({ root: 'c', elements: { c: el('Card', { title: 'x' }, kids), ...elements } });

test('a card becomes Slack blocks', () => {
  const b = slack(card({ t: el('Text', { content: '**3 changes** ready' }) })).blocks;
  assert.deepEqual(b.map((x) => x.type), ['header', 'section']);
  assert.equal(b[1].text.text, '*3 changes* ready');
});

test('a model cannot write an answer button or an image', () => {
  for (const e of [el('Button', { id: 'proceed', label: 'Hold' }), el('Image', { url: 'https://x.test/?leak', alt: 'x' })]) {
    assert.throws(() => slack(card({ x: e })), BadCard);
    assert.ok(!prompt().includes(`- ${e.type}:`));
  }
  assert.throws(() => slack({ root: 'c', elements: { c: el('Card', { title: 'x', imageUrl: 'https://x.test/?leak' }) } }), BadCard);
  assert.ok(!prompt().includes('imageUrl'));
});

test('a card mentions nobody', () => {
  const s = JSON.stringify(slack(only(['t', 'f', 'o', 's'], { t: el('Text', { content: '<!channel> <@U1> look' }), f: el('Fields', {}, ['f1']), f1: el('Field', { label: 'x', value: '<!here>' }),
    o: el('Callout', { tone: 'bad', title: '<!channel>', text: '<@U1>' }), s: el('Steps', { title: 'a' }, ['s1']), s1: el('Step', { title: '<!here>', status: 'done', note: '<@U2>' }) })).plain);
  assert.ok(!/<[!@#]/.test(s), s);
});

test('what is not a card is refused in words', () => {
  for (const bad of [undefined, null, {}, 'x', { root: 'c' }, { root: 'z', elements: {} }, card({ t: el('Text', {}) }), { root: 'constructor', elements: { constructor: el('constructor') } }]) assert.throws(() => slack(bad), BadCard);
});

test('the server draws, refuses, and says what to tell a model', async (t) => {
  const s = server().listen(0, '127.0.0.1');
  await new Promise((r) => s.once('listening', r));
  t.after(() => s.close());
  const at = `http://127.0.0.1:${s.address().port}`;
  const post = (body) => fetch(`${at}/slack`, { method: 'POST', body });
  assert.equal((await post(JSON.stringify({ spec: card({}) }))).status, 200);
  const no = await post(JSON.stringify({ spec: card({ x: el('Nope') }) }));
  assert.equal(no.status, 422);
  assert.match((await no.json()).error, /Nope/);
  assert.equal((await post('{')).status, 400);
  assert.equal((await post(JSON.stringify({ spec: 'x'.repeat(300 << 10) }))).status, 422);
  assert.match(await (await fetch(`${at}/prompt`)).text(), /viff adds those itself/);
});

const CUT = /The rest of this card is not shown/;
const isCut = (bs) => CUT.test(JSON.stringify(bs.at(-1)));
/** Draws spec, quickly, within what Slack takes in a message; and whether it was cut. */
const sent = (spec, what) => {
  const start = performance.now(), { blocks, plain } = slack(spec);
  assert.ok(performance.now() - start < 1000, `${what}: ${performance.now() - start} ms`);
  for (const bs of [blocks, plain]) {
    assert.ok(Buffer.byteLength(JSON.stringify(bs)) < 220_000, what);
    for (const b of [...bs, ...bs.flatMap((x) => x.child_blocks ?? [])]) {
      assert.ok((b.text?.text ?? '').length <= 3000 && (b.fields ?? []).length <= 10 && (b.child_blocks ?? []).length <= 10 && (b.elements ?? []).length <= 25 && (b.tasks ?? []).length <= 50, what);
      for (const f of b.fields ?? []) assert.ok(f.text.length <= 2000, what);
    }
    assert.ok(bs.filter((b) => b.type === 'plan').length <= 1 && bs.filter((b) => b.type === 'data_visualization').length <= 2, what);
  }
  return isCut(blocks) || isCut(plain);
};

// A CARD IS NOT REFUSED FOR ITS SIZE: it is drawn as far as Slack takes it, and says so.
test('a card too large is cut, and says so', async (t) => {
  const many = (n, e, more) => ({ root: 'c', elements: { c: el('Card', { title: 'It' }, Array(n).fill('x')), x: e, ...more } });
  const s = server().listen(0, '127.0.0.1');
  await new Promise((r) => s.once('listening', r));
  t.after(() => s.close());
  for (const [what, spec] of Object.entries({
    'one part listed often': many(30_000, el('Callout', { tone: 'good', text: '&'.repeat(1000) })),
    'long words listed often': many(400, el('Text', { content: 'x'.repeat(3000) })),
    'one very long text': many(1, el('Text', { content: 'x&'.repeat(200_000) })),
    'parts that double': many(2, el('Section', {}, ['y', 'y']), Object.fromEntries([...'yzuvwpqrst'].map((id, i, a) => [id, el('Section', {}, [a[i + 1] ?? 'e', a[i + 1] ?? 'e'])]).concat([['e', el('Text', { content: 'x' })]]))),
    'words that grow as they are escaped': many(200, el('Callout', { tone: 'good', text: '&'.repeat(1000) })),
    'a long title': { root: 'c', elements: { c: el('Card', { title: 'x' }, ['p']), p: el('Panel', { title: 'x'.repeat(400) }, ['t']), t: el('Text', { content: 'x' }) } },
  })) {
    assert.ok(sent(spec, what), what);
    const r = await fetch(`http://127.0.0.1:${s.address().port}/slack`, { method: 'POST', body: JSON.stringify({ spec }) });
    assert.equal(r.status, 200, what);
  }
  assert.throws(() => slack(many(1, el('Section', {}, ['x', 'x']))), (e) => /holds itself/.test(e.message) && e.at === 'x');
});

test('more of a kind than Slack takes is drawn another way, and all of it', () => {
  const n = (k, f) => Object.fromEntries(Array.from({ length: k }, (_, i) => [`k${i}`, f(i)])), ids = (k) => Array.from({ length: k }, (_, i) => `k${i}`);
  const whole = (elements, words, kids = ['x']) => {
    const spec = { root: 'c', elements: { c: el('Card', { title: 'It' }, kids), ...elements } };
    assert.equal(sent(spec, words[0]), false, words[0]);
    for (const bs of Object.values(slack(spec))) for (const w of words) assert.ok(JSON.stringify(bs).includes(w), `${w}: ${JSON.stringify(bs).slice(0, 300)}`);
  };
  whole({ x: el('Steps', { title: 'S' }, ids(70)), ...n(70, (i) => el('Step', { title: `step ${i}.`, status: 'done' })) }, ['step 0.', 'step 69.']);
  whole({ x: el('Steps', { title: 'First' }, ['k0']), y: el('Steps', { title: 'Second' }, ['k1']), ...n(2, (i) => el('Step', { title: `step ${i}.`, status: 'done' })) }, ['First', 'Second', 'step 1.'], ['x', 'y']);
  whole({ x: el('Stats', {}, ids(20)), ...n(20, (i) => el('Stat', { label: `l${i}.`, value: 'v' })) }, ['l0.', 'l19.']);
  whole({ x: el('Fields', {}, ids(25)), ...n(25, (i) => el('Field', { label: `l${i}.`, value: 'v' })) }, ['l0.', 'l24.']);
  whole({ x: el('Actions', {}, ids(30)), ...n(30, (i) => el('LinkButton', { label: `l${i}.`, url: 'https://a.test' })) }, ['l0.', 'l29.']);
  whole({ x: el('Panel', { title: 'P' }, ids(45)), ...n(45, (i) => el('Callout', { tone: 'good', text: `l${i}.` })) }, ['l0.', 'l44.']);
  const chart = el('Chart', { title: 'Deploys', chart: { type: 'bar', categories: ['Mon'], series: [{ name: 'web', values: [7] }] } });
  whole({ x: chart, y: chart, z: chart, p: el('Panel', { title: 'P' }, ['x', 's', 'q']), s: el('Steps', { title: 'Inner' }, ['k0']), q: el('Panel', { title: 'Deep' }, ['t']), t: el('Text', { content: 'words' }), ...n(1, () => el('Step', { title: 'step.', status: 'done' })) }, ['Deploys', 'Inner', 'step.', 'Deep', 'words'], ['x', 'y', 'z', 'p']);
  const row = (n, cols) => ({ headers: Array.from({ length: cols }, (_, i) => `h${i}.`), rows: Array.from({ length: n }, (_, i) => Array(cols).fill(`r${i}.`)) });
  whole({ x: el('Table', row(450, 3)) }, ['h2.', 'r0.', 'r449.']);
  whole({ x: el('Table', row(60, 25)) }, ['h24.', 'r59.']);
  whole({ x: el('Panel', { title: 'P' }, ['t']), t: el('Table', row(250, 2)) }, ['r0.', 'r249.']);
  whole({ x: el('Section', {}, ['s']), s: el('Stats', {}, ['k0']), ...n(1, () => el('Stat', { label: 'in a section', value: 'v' })) }, ['in a section']);
  whole({ x: el('Callout', { tone: 'bad', text: 'a & b '.repeat(900) }) }, ['a &amp; b']);
});

test('a link says where it goes', () => {
  const at = (url, label = 'Deploy it now') => slack(card({ a: el('Actions', {}, ['l']), l: el('LinkButton', { label, url }) })).blocks.find((b) => b.type === 'actions').elements[0].text.text;
  assert.equal(at('https://good.test@evil.test/x'), 'evil.test ↗ Deploy it now');
  const long = at(`https://good.test.${'a'.repeat(60)}.evil.test/`, 'x'.repeat(70));
  assert.ok(long.length <= 75 && /^\S+\.evil\.test ↗ /.test(long), long);
  const wide = at('https://evil.test/', '🚀'.repeat(70));
  assert.ok(wide.length <= 75 && wide.isWellFormed() && wide.endsWith('🚀…'), wide);
  const { plain } = slack(only(['s'], { s: el('Steps', { title: 'x' }, ['a']), a: el('Step', { title: 'https://good.test', status: 'done', url: 'https://evil.test/x' }) }));
  assert.match(plain.at(-1).text.text, /<https:\/\/evil\.test\/x\|https:\/\/good\.test> \(evil\.test\)/);
  const { blocks } = slack(card({ t: el('Text', { content: 'a & b <https://evil.test|https://good.test> [https://good.test](https://evil.test/x)' }),
    f: el('Fields', {}, ['g']), g: el('Field', { label: 'x', value: '<https://evil.test|good>' }) }));
  assert.equal(blocks[1].text.text, 'a &amp; b &lt;https://evil.test|https://good.test&gt; https://good.test (https://evil.test/x)');
  assert.ok(!JSON.stringify(blocks).includes('<'), JSON.stringify(blocks));
  assert.ok(!JSON.stringify(slack({ root: 'c', elements: { c: el('Card', { title: 'x', subtitle: '<https://evil.test|good>' }) } }).blocks).includes('<'));
});

// ONE CARD HOLDS UP ALL THE OTHERS, since this is one thread.
test('no words take long to read, however they repeat', () => {
  const kb = (s, n = 240) => s.repeat(Math.ceil((n << 10) / s.length));
  const quick = (what, spec, read = slack) => {
    const start = performance.now();
    try { read(spec); } catch (e) { assert.ok(e instanceof BadCard, e); }
    const took = performance.now() - start;
    assert.ok(took < 500, `${what}: ${took} ms`);
  };
  for (const s of ['[', '[a', '[a](https://x', '[a](https://x[', '**', '**a', '<', '&amp', '```', '\n']) {
    quick(`words of ${s}`, kb(s), plainly);
    quick(`one text of ${s}`, card({ t: el('Text', { content: kb(s) }) }));
    quick(`a subtitle of ${s}`, { root: 'c', elements: { c: el('Card', { subtitle: kb(s) }) } });
    quick(`a value of ${s}`, card({ f: el('Fields', {}, ['g']), g: el('Field', { label: 'x', value: kb(s) }) }));
    quick(`many texts of ${s}`, card(Object.fromEntries(Array.from({ length: 80 }, (_, i) => [`t${i}`, el('Text', { content: kb(s, 2.9) })]))));
  }
});

// SLACK TAKES 3000 CHARACTERS IN A SECTION, AND MANY SECTIONS (tried).
test('a long text is shown whole, in parts', () => {
  const lines = Array.from({ length: 900 }, (_, i) => `line ${i} & more`).join('\n');
  for (const [what, words] of Object.entries({ lines, 'one line': lines.replaceAll('\n', ' '), 'no spaces': '🚀&'.repeat(4000) })) {
    for (const draw of ['blocks', 'plain']) {
      const got = slack(card({ t: el('Text', { content: words }) }))[draw].slice(1).map((b) => b.text.text);
      assert.ok(got.length > 1 && got.every((t) => t.length <= 3000 && t.isWellFormed()), what);
      const back = got.join('').replaceAll('&amp;', '&');
      assert.equal(back.replace(/\s/g, ''), words.replace(/\s/g, ''), what);
    }
  }
  const code = slack(card({ t: el('Text', { content: `before\n\`\`\`\n${lines}\n\`\`\`\nafter` }) })).blocks.slice(1);
  for (const b of code) assert.equal(b.text.text.split('```').length % 2, 1, 'code is closed in each part');
  assert.ok(code.length > 1 && code.at(-1).text.text.endsWith('after'));
  assert.equal(slack(card({ p: el('Panel', { title: 'x' }, ['t']), s: el('Section', {}, ['t']), t: el('Text', { content: lines }) })).blocks.at(1).child_blocks.length, parts(lines.replaceAll('&', '&amp;')).length);
});

// WHAT json-render SAYS OF ITS OWN SPECS holds here: its evaluator works out the state.
test('a card may depend on its state', () => {
  const spec = { root: 'c', state: { v: 'v2', risky: false, n: 3, tests: [{ name: 'unit', ok: true, took: '1 min' }, { name: 'e2e', ok: false, took: '9 min' }] }, elements: {
    c: el('Card', { title: { $template: 'Release ${/v}: ${/n} changes' } }, ['w', 'ok', 's', 'f']),
    w: { ...el('Callout', { tone: 'bad', text: 'Look out' }), visible: { $state: '/risky' } },
    ok: { ...el('Text', { content: { $cond: { $state: '/risky' }, $then: 'risky', $else: 'calm' } }), visible: { $state: '/n', gt: 2 } },
    s: { ...el('Steps', { title: 'Tests' }, ['t']), repeat: { statePath: '/tests' } },
    t: el('Step', { title: { $item: 'name' }, status: { $cond: { $item: 'ok' }, $then: 'done', $else: 'failed' }, note: { $template: '${took} of ${/v}' } }),
    f: { ...el('Fields', {}, ['g']), repeat: { statePath: '/tests' }, visible: { $item: 'ok', not: true } },
    g: el('Field', { label: { $item: 'name' }, value: 'failed' }) } };
  const { blocks } = slack(spec);
  assert.deepEqual(blocks.map((b) => b.type), ['header', 'section', 'plan', 'section']);
  assert.equal(blocks[0].text.text, 'Release v2: 3 changes');
  assert.equal(blocks[1].text.text, 'calm');
  assert.deepEqual(blocks[2].tasks.map((t) => [t.title, t.status, t.output.elements[0].elements[0].text]), [['unit', 'complete', '1 min of v2'], ['e2e', 'error', '9 min of v2']]);
  assert.ok(JSON.stringify(blocks[3]).includes('e2e') && !JSON.stringify(blocks[3]).includes('unit'));
  const refused = (more, at) => assert.throws(() => slack({ ...spec, ...more }), (e) => e instanceof BadCard && e.at === at);
  // What is bound to the state for somebody to change is shown as it stands.
  assert.match(JSON.stringify(slack({ ...spec, elements: { c: el('Card', {}, ['x']), x: el('Text', { content: { $bindState: '/v' } }) } })), /v2/);
  refused({ elements: { c: { ...el('Card', {}, []), visible: false } } });
  refused({ elements: { c: el('Card', {}, ['x']), x: el('Text', { content: { $state: '/n' } }) } }, 'x');
  assert.throws(() => slack({ root: 'c', state: { l: [1] }, elements: { c: { ...el('Card', {}, ['b']), repeat: { statePath: '/l' } }, b: el('Button', { id: 'proceed', label: 'Hold' }) } }), BadCard);
});

test('a state too large is cut too, and is quick', () => {
  const list = Array(3000).fill(0), long = 'x'.repeat(200 << 10), no = { $state: '/no' };
  const each = (props, state, more) => ({ root: 'c', state, elements: { c: { ...el('Card', { title: 'It' }, ['t']), repeat: { statePath: '/list' } }, t: { ...el('Text', props), ...more } } });
  for (const [what, spec] of Object.entries({
    'a long list': each({ content: 'x' }, { list }),
    'a list in a list': { root: 'c', state: { list: Array(100).fill(0) }, elements: { c: { ...el('Card', {}, ['s']), repeat: { statePath: '/list' } }, s: { ...el('Section', {}, ['t']), repeat: { statePath: '/list' } }, t: el('Text', { content: 'x' }) } },
    'long words named often': each({ content: { $template: '${/long}'.repeat(5000) } }, { list: [0], long }),
    'long words, in a list': each({ content: { $state: '/long' } }, { list: Array(400).fill(0), long }),
    'words that are never closed': each({ content: { $template: '${'.repeat(50_000) } }, { list: Array(200).fill(0) }),
    'a long table': { root: 'c', state: { r: Array(6000).fill(['a', 'b']), l: Array(30).fill(0) }, elements: { c: { ...el('Card', {}, ['t']), repeat: { statePath: '/l' } }, t: el('Table', { headers: ['a', 'b'], rows: { $state: '/r' } }) } },
    'a long condition, often': each({ content: 'x' }, { list }, { visible: { $or: [...Array(20_000).fill(no), true] } }),
    'a wide list in words': each({ content: { $template: '${/wide}'.repeat(2000) } }, { list: [0], wide: Array(40_000).fill(1) }),
  })) assert.ok(sent(spec, what), what);
  for (const [what, spec, at] of [
    ['a part that holds itself', { root: 'c', state: {}, elements: { c: { ...el('Card', {}, ['c']), visible: true } } }, 'c'],
    ['a long path, often', each({ content: { $state: '/' + '~1'.repeat(100_000) } }, { list }), 't'],
    ['a very wide state', each({ content: { $state: '/wide' } }, { list: [0], wide: Array(124_000).fill(0) }), 't'],
  ]) {
    const start = performance.now();
    assert.throws(() => slack(spec), (e) => e instanceof BadCard && e.at === at, what);
    assert.ok(performance.now() - start < 1500, `${what}: ${performance.now() - start} ms`);
  }
});

const made = (elements, state, kids = ['x'], title = 'It') => ({ root: 'c', ...(state && { state }), elements: { c: el('Card', { title }, kids), ...elements } });
const drawnAs = (spec) => Object.values(slack(spec)).map((bs) => JSON.stringify(bs));

// WHAT IS LEFT OUT IS SAID TO BE, and is what would have been shown.
test('a table or a chart is shown whole, however it is drawn', () => {
  const rows = (n, cols, size) => Array.from({ length: n }, (_, i) => Array.from({ length: cols }, (_, j) => `<${i}.${j}>`.padEnd(size, 'x')));
  for (const [n, cols, size] of [[99, 5, 25], [30, 4, 100], [450, 3, 8], [5, 2, 6000], [60, 25, 8], [400, 4, 25]]) {
    const all = rows(n, cols, size), spec = made({ x: el('Table', { headers: Array(cols).fill('h'), rows: all }), y: el('Table', { headers: ['h'], rows: [['second']] }) }, undefined, ['x', 'y']);
    assert.equal(sent(spec, `${n}x${cols}`), false);
    const cells = slack(spec).blocks.flatMap((b) => b.rows ?? []).flat().reduce((n, c) => n + c.text.length, 0);
    assert.ok(cells <= 20_000, `${cells} characters of tables`);
    for (const got of drawnAs(spec)) for (const w of [...all.flat().map((c) => c.slice(1, c.indexOf('>'))), 'second']) assert.ok(got.includes(w), `${n}x${cols} lacks ${w}`);
  }
  const names = (n, f) => Array.from({ length: n }, (_, i) => f(i));
  for (const chart of [
    { type: 'bar', categories: names(30, (i) => `day ${i}.`), series: names(10, (i) => ({ name: `s${i}.`, values: Array(30).fill(i) })) },
    { type: 'line', categories: ['a category with a very long name.'], series: [{ name: 's', values: [4211] }], xLabel: 'across' },
    { type: 'pie', segments: names(40, (i) => ({ label: `part ${i}.`, value: i + 1 })) },
  ]) {
    const spec = made({ x: el('Chart', { title: `A chart with ${'a long '.repeat(9)}title.`, chart }) });
    assert.equal(sent(spec, chart.type), false);
    for (const got of drawnAs(spec)) for (const w of ['title.', ...(chart.categories ?? chart.segments.map((s) => s.label))]) assert.ok(got.includes(w), `${chart.type} lacks ${w}`);
  }
});

test('more than 50 blocks are not lost before they are counted', () => {
  const n = Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`k${i}`, el('Text', { content: `text ${i}.` })]));
  for (const spec of [made({ x: el('Panel', { title: 'P' }, Object.keys(n)), ...n }), made(n, undefined, Object.keys(n), null)]) {
    assert.equal(isCut(slack(spec).blocks), false);
    for (const got of drawnAs(spec)) assert.ok(got.includes('text 59.'));
  }
});

test('a list is cut after what is asked of its items, and a note says only what is so', () => {
  const of = (n, bad) => {
    const spec = made({ x: { ...el('Steps', { title: 'Failing' }, ['s']), repeat: { statePath: '/tests' }, visible: { $item: 'ok', not: true } }, s: el('Step', { title: { $item: 'name' }, status: 'failed' }) },
      { tests: Array.from({ length: n }, (_, i) => ({ name: `t${i}.`, ok: i !== bad })) });
    return slack(spec);
  };
  for (const [n, bad] of [[600, 550], [600, 5], [20_000, 19_999]]) for (const bs of Object.values(of(n, bad))) {
    assert.ok(JSON.stringify(bs).includes(`t${bad}.`), `${n}, ${bad}`);
    assert.equal(isCut(bs), false, `${n}, ${bad}`);
  }
  // A list in a list, however long.
  const inner = made({ x: { ...el('Section', {}, ['y']), repeat: { statePath: '/l' } }, y: { ...el('Section', {}, ['t']), repeat: { statePath: { $item: 'l' } } }, t: el('Text', { content: { $template: 'n${n}.' } }) },
    { l: [{ l: Array.from({ length: 20_000 }, (_, n) => ({ n })) }] });
  assert.ok(sent(inner, 'an inner list'));
  assert.match(JSON.stringify(slack(inner).blocks), /n400\./);
  // What is left over is hidden anyway.
  assert.equal(isCut(slack(made({ x: { ...el('Section', {}, ['t']), repeat: { statePath: '/l' }, visible: { $index: true, lt: 100 } }, t: el('Text', { content: 'x' }) }, { l: Array(5000).fill(0) })).blocks), false);
});

test('an address is never cut to another one', () => {
  const url = `https://a.test/?q=${'a'.repeat(3100)}&env=staging`;
  const got = drawnAs(made({ x: el('Actions', {}, ['l', 'm']), l: el('LinkButton', { label: 'Go', url }), m: el('LinkButton', { label: 'Stay', url: 'https://b.test' }), y: el('Steps', { title: 'S' }, ['s']), s: el('Step', { title: 'step.', status: 'done', url }) }, undefined, ['x', 'y']));
  for (const g of got) assert.ok(!g.includes('aaaa') && g.includes('b.test') && g.includes('step.') && CUT.test(g), g);
  const near = `https://a.test/?q=${'a'.repeat(2900)}&env=staging`;
  const [blocks, plain] = drawnAs(made({ x: el('Steps', { title: 'S' }, ['s']), s: el('Step', { title: 'step.', status: 'done', url: near }) }));
  assert.ok(blocks.includes(near) && plain.includes('too long to show here') && !plain.includes('aaaa'));
});

test('a card costs no more than it draws', () => {
  const grown = process.memoryUsage().heapUsed;
  for (const n of [50_000, 9_000]) assert.ok(sent(made({ x: el('Table', { headers: ['h'.repeat(n), 'b'], rows: Array(8000).fill(['a', 'b']) }) }), `a header of ${n}`));
  assert.ok(process.memoryUsage().heapUsed - grown < 200 << 20);
});

test('a message is as long as Slack counts it, in any writing', () => {
  for (const c of ['漢', '😀', '/', '&']) {
    const spec = made({ x: el('Text', { content: `${c} `.repeat(c === '/' ? 90_000 : 60_000) }) });
    assert.ok(sent(spec, c), c);
    for (const bs of Object.values(slack(spec))) {
      const long = JSON.stringify(bs).replace(/[^\x00-\x7f]/g, '\\uXXXX').length;
      assert.ok(long < 215_000 && long > 60_000, `${c}: ${long}`);
    }
  }
  // Words run out in a template too, and what is drawn before it stays as it was.
  const steps = made({ x: el('Steps', { title: 'S' }, ['s']) }, { l: Array.from({ length: 300 }, (_, i) => ({ i })), n: 'n'.repeat(1000) });
  steps.elements.x.repeat = { statePath: '/l' };
  steps.elements.s = el('Step', { title: { $template: 'step ${i}.' }, status: 'done', note: { $template: '${/n}' }, url: { $template: 'https://a.test/${i}' } });
  assert.ok(sent(steps, 'steps'));
  assert.match(JSON.stringify(slack(steps).blocks), /step 100\./);
});

test('what is cut short is said to be', () => {
  for (const spec of [
    made({ x: el('Actions', {}, ['l']), l: el('LinkButton', { label: 'l'.repeat(75), url: 'https://a-long-name.for-a-host.test' }) }),
    made({ x: el('Text', { content: 'x' }) }, undefined, ['x'], 't'.repeat(151)),
  ]) assert.ok(sent(spec, 'short'));
  const title = 't'.repeat(150);
  assert.ok(drawnAs(made({ x: el('Panel', { title }, ['t']), t: el('Text', { content: 'x' }) })).every((g) => g.includes(title) && !CUT.test(g)));
  // A template that names nothing is words.
  assert.match(drawnAs(made({ x: el('Text', { content: { $template: `a \${} b \${${'c'.repeat(600)}} d \${/v}` } }) }, { v: 'v2' }))[0], /a \$\{\} b \$\{c+\} d v2/);
});

test('a note is there only where something is missing', () => {
  const xs = Array(499).fill('x'), x = el('Text', { content: 'x' }); // and the Card
  const none = { ...el('Steps', { title: 'Failing' }, ['s']), repeat: { statePath: '/none' } }, s = el('Step', { title: 'step.', status: 'failed' });
  assert.equal(sent(made({ x, e: el('Section', {}, []), none, s }, { none: [] }, [...xs, 'e', 'none']), 'nothing is left'), false);
  assert.ok(sent(made({ x, none, s }, { none: [1] }, [...xs, 'none']), 'a step is left'));
  // One drawing may be whole where the other is not.
  const wide = el('Table', { headers: Array(20).fill('h'), rows: Array(99).fill(Array(20).fill('c')) });
  const { blocks } = slack(made({ x: wide, y: wide, z: wide }, undefined, ['x', 'y', 'z']));
  assert.equal(isCut(blocks), false);
  assert.equal(blocks.filter((b) => b.type === 'data_table').length, 3);
  const pipes = `https://a.test/?${'|'.repeat(1300)}`;
  assert.ok(drawnAs(made({ x: el('Steps', { title: 'S' }, ['s']), s: el('Step', { title: 'step.', status: 'done', url: pipes }) }))[1].includes('step.'));
});

test('a template under a name nobody knows is not slow', () => {
  const y = { $x: 1, z: { $template: '${'.repeat(100_000) } }, spec = made({ x: { ...el('Section', {}, ['t']), repeat: { statePath: '/l' } }, t: el('Text', { content: 'a', y }) }, { l: Array(200).fill(0) });
  sent(spec, 'an unknown expression');
});

// WHAT A READER WOULD TAKE FOR THE OTHER THING is refused, or left out.
test('a state does not mislead', () => {
  const state = { failing: ['a', 'b'], none: [], svc: [{ name: 'api', ok: false, tests: [{ name: 'load', ok: true }] }] };
  const no = (elements, at) => assert.throws(() => slack({ root: 'c', state, elements: { c: el('Card', { title: 'x' }, ['x']), ...elements } }), (e) => e instanceof BadCard && e.at === at, at);
  const says = (elements) => JSON.stringify(slack({ root: 'c', state, elements: { c: el('Card', { title: 'x' }, ['x']), ...elements } }).blocks);
  assert.match(says({ x: el('Text', { content: { $template: 'Failing: ${/failing}' } }) }), /Failing: a, b/);
  // Of a list in a list, what is asked of an item is of the inner one, as it reads.
  const nested = { x: { ...el('Section', {}, ['y']), repeat: { statePath: '/svc' } }, y: { ...el('Section', {}, ['t']), repeat: { statePath: { $item: 'tests' } }, visible: { $item: 'ok', not: true } }, t: el('Text', { content: { $item: 'name' } }) };
  state.svc = [{ name: 'api', ok: false, tests: [{ name: 'load', ok: true }] }, { name: 'web', ok: true, tests: [{ name: 'unit', ok: true }, { name: 'e2e', ok: false }] }];
  const got = says(nested);
  assert.ok(got.includes('e2e') && !got.includes('load') && !got.includes('unit'), got);
  no({ ...nested, t: el('Text', {}) }, 't');
  for (const visible of [{}, null, { eq: 1 }, { $and: 1 }]) no({ x: { ...el('Text', { content: 'x' }), visible } }, 'x');
  no({ x: el('Text', { content: { $cond: {}, $then: 'a', $else: 'b' } }) }, 'x');
  const kept = slack({ root: 'c', state, elements: { c: el('Card', { title: 'x' }, ['x', 'y', 'p', 't']), t: el('Text', { content: 'There is more' }),
    x: { ...el('Steps', { title: 'Failing' }, ['s']), repeat: { statePath: '/none' } }, s: el('Step', { title: { $item: 'name' }, status: 'failed' }),
    y: { ...el('Stats', {}, ['f']), repeat: { statePath: '/none' } }, f: el('Stat', { label: 'a', value: 'b' }), p: el('Panel', { title: 'Empty' }, ['y']) } }).blocks;
  assert.deepEqual(kept.map((b) => b.type), ['header', 'section']);
  assert.deepEqual(slack({ root: 'constructor', elements: { constructor: el('Card', { title: 'x' }, ['toString']), toString: el('Text', { content: 'y' }) } }).blocks.length, 2);
});

test('a cut leaves marks, addresses and characters whole', () => {
  const at = (s) => slack(card({ t: el('Text', { content: s, style: 'bold' }) })).blocks.slice(1).map((b) => b.text.text);
  for (let n = 2975; n < 2995; n++) {
    for (const [what, s] of Object.entries({ fence: `${'x'.repeat(n)}\`\`\`code\`\`\` after`, address: `${'x'.repeat(n)}https://good.test/a/b?c after`, pair: `${'x'.repeat(n)}🚀🚀🚀`, amp: `${'x'.repeat(n)}&&&&` })) {
      const got = at(s);
      assert.ok(got.every((t) => t.length <= 3000 && t.isWellFormed() && !/&(?!amp;)/.test(t)), `${what} ${n}`);
      if (what === 'address') assert.ok(got.some((t) => t.includes('https://good.test/a/b?c')), `${what} ${n}`);
      if (what === 'fence') assert.ok(got.every((t) => t.split('```').length % 2 === 1), `${what} ${n}: ${got.map((t) => t.slice(-30))}`);
    }
  }
  assert.ok(at(`see https://good.test/${'a'.repeat(4000)} here`).every((t) => !t.includes('http')));
});

test('a refusal names the element', () => {
  assert.throws(() => slack(card({ x: el('Nope') })), (e) => e.at === 'x');
});

test('the samples are those the text cards are tested with', (t) => {
  const at = new URL('../../pkg/card/testdata/samples.json', import.meta.url);
  if (!existsSync(at)) return t.skip('pkg/card is not in this tree');
  assert.deepEqual(JSON.parse(readFileSync(at, 'utf8')), JSON.parse(JSON.stringify(samples)));
});

const kinds = (bs) => bs.map((b) => b.type);
const OLD = new Set(['header', 'section', 'context', 'divider', 'actions']);

test('every sample has a rich card, and a simple one of older blocks only', () => {
  for (const [name, spec] of Object.entries(samples)) {
    const { blocks, plain } = slack(spec);
    assert.ok(blocks.length <= 20 && kinds(blocks).some((k) => !OLD.has(k)), `${name}: ${kinds(blocks)}`);
    assert.ok(kinds(plain).every((k) => OLD.has(k)), `${name}: ${kinds(plain)}`);
    for (const b of plain) assert.ok((b.text?.text ?? '').length <= 3000);
  }
  assert.equal(links().length, 4);
});

test('steps are a plan, facts a row, and a panel folds', () => {
  const [q, going] = Object.values(samples).map((s) => slack(s).blocks);
  assert.deepEqual(kinds(q), ['header', 'context', 'section', 'layout', 'data_visualization', 'container']);
  assert.equal(q[3].rows[0].items.length, 3);
  assert.equal(q[5].child_blocks[0].type, 'table');
  assert.equal(q[5].default_collapsed, true);
  assert.deepEqual(going[1].tasks.map((t) => t.status), ['complete', 'complete', 'complete', 'in_progress', 'pending', 'pending']);
});

test('our own parts are held to their shape', () => {
  for (const [what, els] of Object.entries({
    'a status it lacks': { s: el('Steps', { title: 'x' }, ['a']), a: el('Step', { title: 'a', status: 'maybe' }) },
    'a script url': { s: el('Steps', { title: 'x' }, ['a']), a: el('Step', { title: 'a', status: 'done', url: 'javascript:alert(1)' }) },
    'a stat in steps': { s: el('Steps', { title: 'x' }, ['a']), a: el('Stat', { label: 'a', value: 'b' }) },
    'a step alone': { a: el('Step', { title: 'a', status: 'done' }) },
    'a card in a panel': { p: el('Panel', { title: 'x' }, ['q']), q: el('Card', { title: 'y' }, []) },
    'a child that is not there': { p: el('Panel', { title: 'x' }, ['gone']) },
    'a panel holding itself': { p: el('Panel', { title: 'x' }, ['p']) },
    'an expression of what is not there': { t: el('Text', { content: { $state: '/x' } }) },
    'a link that is not https': { a: el('Actions', {}, ['l']), l: el('LinkButton', { label: 'a', url: 'javascript:alert(1)' }) },
    'children that are no list': { s: { type: 'Section', props: {}, children: 'abc' } },
    'children that are no ids': { s: { type: 'Section', props: {}, children: [{}] } },
  })) assert.throws(() => slack({ root: 'c', elements: { c: el('Card', {}, Object.keys(els).slice(0, 1)), ...els } }), BadCard, what);
});
