import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import { BadCard, plainly, prompt, slack } from './card.mjs';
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

test('a card is bounded by what it draws, and the server outlives one that is too large', async (t) => {
  const many = (n, e, more) => ({ root: 'c', elements: { c: el('Card', {}, Array(n).fill('x')), x: e, ...more } });
  const s = server().listen(0, '127.0.0.1');
  await new Promise((r) => s.once('listening', r));
  t.after(() => s.close());
  for (const [what, spec] of Object.entries({
    'one part listed often': many(30_000, el('Callout', { tone: 'good', text: '&'.repeat(1000) })),
    'long words listed often': many(400, el('Text', { content: 'x'.repeat(3000) })),
    'a part that holds itself': many(1, el('Section', {}, ['x', 'x'])),
    'parts that double': many(2, el('Section', {}, ['y', 'y']), Object.fromEntries([...'yzuvwpqrst'].map((id, i, a) => [id, el('Section', {}, [a[i + 1] ?? 'e', a[i + 1] ?? 'e'])]).concat([['e', el('Text', { content: 'x' })]]))),
    'words that grow as they are escaped': many(200, el('Callout', { tone: 'good', text: '&'.repeat(1000) })),
  })) {
    const r = await fetch(`http://127.0.0.1:${s.address().port}/slack`, { method: 'POST', body: JSON.stringify({ spec }) });
    assert.equal(r.status, 422, what);
    assert.match((await r.json()).error, /too large/, what);
  }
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
  assert.throws(() => slack(card({ t: el('Text', { content: 'x'.repeat(3001) }) })), (e) => e.at === 't');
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
    'a panel in a panel': { p: el('Panel', { title: 'x' }, ['q']), q: el('Panel', { title: 'y' }, []) },
    'an empty panel': { p: el('Panel', { title: 'x' }) },
    'a child that is not there': { p: el('Panel', { title: 'x' }, ['gone']) },
    'a panel holding itself': { p: el('Panel', { title: 'x' }, ['p']) },
    'repeat': { s: { ...el('Stats', {}, []), repeat: { statePath: '/x' } } },
    'repeat, in a standard part': { s: { ...el('Section', {}, []), repeat: { statePath: '/x' } } },
    'an expression': { t: el('Text', { content: { $state: '/x' } }) },
    'a link that is not https': { a: el('Actions', {}, ['l']), l: el('LinkButton', { label: 'a', url: 'javascript:alert(1)' }) },
    'children that are no list': { s: { type: 'Section', props: {}, children: 'abc' } },
    'children that are no ids': { s: { type: 'Section', props: {}, children: [{}] } },
  })) assert.throws(() => slack({ root: 'c', elements: { c: el('Card', {}, Object.keys(els).slice(0, 1)), ...els } }), BadCard, what);
});
