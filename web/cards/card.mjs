// What a card may hold, and how a json-render spec becomes one. No network and no secrets.
//
// The standard components are json-render's own, drawn by its Slack adapter. Those in `ours` are
// viff's, for Slack blocks that the standard set does not reach: steps, facts in a row, a panel.
import { cardToBlockKit } from '@chat-adapter/slack/blocks';
import { standardComponentDefinitions, toCard } from '@json-render/chat';
import { evaluateStaticSpec, getByPath } from '@json-render/core';
import { z } from 'zod';

/** What is wrong with a card, and at which of its elements. */
export class BadCard extends Error {
  constructor(message, at) { super(at === undefined ? message : `${at}: ${message}`); this.at = at; }
}

// These bound what one card draws: an element may be listed many times, so the size of a spec does not. A
// CARD OVER THEM IS CUT AND SAYS SO, and is not refused. MOST_WORDS is what Slack takes in one message,
// as it is sent (tried: 220 KB, and not 250).
const MOST_DRAWN = 500, MOST_WORDS = 200_000;
// And these are what Slack takes of one kind (tried). What is over is drawn in older blocks.
const MOST_TASKS = 50, MOST_CHARTS = 2, MOST_ROWS = 99, MOST_COLUMNS = 20;

// A model writes a card, so parts of the standard set are left out. A Button: what answers a
// question is laid by the iod from the question's own options, or a model could write "Hold" on
// `proceed`. An image, the Card's own included: Slack fetches its url, which would carry out
// whatever a model put in it.
const { Button, Image, ...rest } = standardComponentDefinitions;
const https = z.url({ protocol: /^https$/ });
const words = (most) => z.string().min(1).max(most);
const standard = { ...rest,
  // Words as long as Slack takes them, so that none are cut without a word said. A Text may be longer: it
  // is sent in parts (parts).
  Card: { ...rest.Card, props: rest.Card.props.omit({ imageUrl: true }).extend({ subtitle: words(3000).nullish() }).strict() },
  Text: { ...rest.Text, props: rest.Text.props.extend({ content: z.string().min(1) }) },
  Field: { ...rest.Field, props: rest.Field.props.extend({ label: words(500) }) },
  Actions: { ...rest.Actions, description: 'Row of LinkButton elements.' },
  LinkButton: { ...rest.LinkButton, description: 'A button that opens an https URL.', props: z.object({ label: z.string().min(1).max(75), url: https }).strict() },
};

const maybe = (t) => t.nullish();
const tone = z.enum(['good', 'warn', 'bad', 'info']);

const ours = {
  Steps: {
    props: z.object({ title: words(150) }).strict(),
    slots: ['default'],
    description: 'Progress through a process, each step with its status. Children are Step elements, in order.',
    example: { title: 'Releasing v1.2.0' },
  },
  Step: {
    props: z.object({ title: words(150), status: z.enum(['waiting', 'running', 'done', 'failed']), note: maybe(words(2000)), url: maybe(https) }).strict(),
    slots: [],
    description: 'One step of Steps. note is a short sentence on it, url an https link to its detail.',
    example: { title: 'Run the tests', status: 'done', note: '412 passed' },
  },
  Stats: {
    props: z.object({}).strict(),
    slots: ['default'],
    description: 'Short facts side by side. Children are Stat elements, 2 to 6 look best; use it for the numbers that matter.',
  },
  Stat: {
    props: z.object({ label: words(40), value: words(60), tone: maybe(tone) }).strict(),
    slots: [],
    description: 'One fact of Stats.',
    example: { label: 'Tests', value: '412 passed', tone: 'good' },
  },
  Panel: {
    props: z.object({ title: words(150), subtitle: maybe(words(150)), collapsed: maybe(z.boolean()) }).strict(),
    slots: ['default'],
    description: 'A box with a title that folds. Put detail few people need in it, collapsed. It holds anything but another Card; a Chart and Steps are drawn in it as text.',
    example: { title: 'What changed', collapsed: true },
  },
  Callout: {
    props: z.object({ tone, title: maybe(words(150)), text: z.string().min(1) }).strict(),
    slots: [],
    description: 'The one thing to know first: good, warn, bad or info. At most one or two in a card.',
    example: { tone: 'warn', title: 'Check this', text: 'The old endpoint is removed.' },
  },
};

const known = { ...standard, ...ours };

/** What to tell a model that writes a card. */
export const prompt = () => {
  const shape = ({ props }) => { const { $schema, additionalProperties, ...s } = z.toJSONSchema(props, { io: 'input' }); return JSON.stringify(s); };
  return `Answer one JSON object, a card: {"root": "<id>", "elements": {"<id>": {"type": "<part>", "props": {...}, "children": ["<id>", ...]}}}.
The root is a Card. An element is listed as a child once, and nothing holds itself.

The parts, each with the JSON Schema of its props:
${Object.entries(known).map(([name, d]) => `- ${name}: ${d.description ?? ''} ${d.slots?.length ? 'It has children.' : 'It has no children.'}\n  ${shape(d)}`).join('\n')}

- Write values out where you can. A card may also have "state", an object beside root and elements, and then
  {"$state": "/a/b"} stands for a value in it, {"$template": "\${/a/b} of \${/c}"} for words with values in
  them, "visible": {"$state": "/a", "eq": "x"} on an element for when it is shown, and
  "repeat": {"statePath": "/list"} on an element for its children once for each of a list, where
  {"$item": "name"} is a member of the one at hand. A value must be what the prop takes: $template makes
  words of a number, and of a list by its members.
- Never write a button that answers or decides something: viff adds those itself.
- Put Steps and a Chart in the Card and not in a Panel. One Steps and two Charts are drawn as such, and more of them as text.
- Lead with what matters. Prefer Stats, Steps and a Chart to paragraphs, and fold detail into a collapsed Panel.
`;
};

const mark = { good: ':large_green_circle:', warn: ':warning:', bad: ':red_circle:', info: ':information_source:' };
const stepMark = { waiting: ':white_circle:', running: ':hourglass_flowing_sand:', done: ':white_check_mark:', failed: ':x:' };
const stepStatus = { waiting: 'pending', running: 'in_progress', done: 'complete', failed: 'error' };
const section = (text) => ({ type: 'section', text: { type: 'mrkdwn', text } });
const plainText = (text) => ({ type: 'plain_text', text });
const rich = (text) => ({ type: 'rich_text', elements: [{ type: 'rich_text_section', elements: [{ type: 'text', text }] }] });
// Slack's three characters; and ** as people write it, which mrkdwn has as *.
const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
const md = (s) => esc(s).replace(/\*\*(.+?)\*\*/g, '*$1*');
const asText = new Set(['Chart', 'Steps', 'Panel']); // in a panel, which takes none of them

const rest$ = { type: 'context', elements: [{ type: 'mrkdwn', text: 'The rest of this card is not shown: it is too large.' }] };

const chunk = (xs, n) => Array.from({ length: Math.ceil(xs.length / n) }, (_, i) => xs.slice(i * n, i * n + n));

/** A grid as text, for where Slack draws none: a section, or several. */
const grid = (rows) => {
  const wide = rows[0].map((_, i) => rows.reduce((n, r) => Math.max(n, [...(r[i] ?? '')].length), 0));
  return parts('```\n' + rows.map((r) => esc(r.map((c, i) => c.padEnd(wide[i])).join('  ').trimEnd())).join('\n') + '\n```').map(section);
};
const cell = (c) => c.text ?? '';

/** The same blocks in only those Slack has always had. */
const simple = (b) => {
  if (b.type === 'data_table' || b.type === 'table') return grid(b.rows.map((r) => r.map(cell)));
  if (b.type !== 'data_visualization') return [b];
  const { chart, title } = b;
  const rows = chart.segments
    ? chart.segments.map((s) => [s.label, String(s.value)])
    : [['', ...chart.series.map((s) => s.name)], ...chart.axis_config.categories.map((c, i) => [c, ...chart.series.map((s) => String(s.data[i].value))])];
  return [section(`*${esc(title)}*`), ...grid(rows)];
};

// Slack's three characters where a writer put them in words that json-render sends as mrkdwn: `<…>` is a
// mention, or a link that can be shown as another address. Markdown's own link says its address too.
// Neither part of the pattern runs on past the next `[`, or a text of nothing else takes seconds.
export const plainly = (v) => (typeof v === 'string' ? esc(v.replace(/&(amp|lt|gt);/g, (_, e) => ({ amp: '&', lt: '<', gt: '>' })[e]))
  .replace(/\[([^[\]\n]{1,500})\]\((https?:\/\/[^)\s|[]{1,2000})\)/g, '$1 ($2)') : v);
const said = { Text: ['content'], Field: ['label', 'value'] };
/** At most n of s, as JavaScript counts, and no character of it halved. */
const cut = (s, n) => {
  if (s.length <= n) return s;
  let out = '';
  for (const c of s) { if (out.length + c.length >= n) break; out += c; }
  return `${out}…`;
};
/** The host a url opens, of which the end is what says whose it is. */
const hostOf = (url) => { const h = new URL(url).hostname; return h.length > 34 ? `…${h.slice(-33)}` : h; };
/** A link button says where it goes, since it stands near the buttons that answer; and says it first,
 * since Slack shortens a label that is too wide for a phone at its end. */
const goes = ({ label, url }) => ({ url, label: `${hostOf(url)} ↗ ${cut(label, 36)}` });

// Slack reads `<!channel>`, `<@U…>` and `<#C…>` in mrkdwn as a mention. A card tells; it does not call.
const quiet = (v) => {
  if (Array.isArray(v)) return v.map(quiet);
  if (v === null || typeof v !== 'object') return v;
  const out = Object.fromEntries(Object.entries(v).map(([k, x]) => [k, quiet(x)]));
  if (out.type === 'mrkdwn' && typeof out.text === 'string') out.text = out.text.replace(/<(?=[!@#])/g, '&lt;');
  return out;
};

const SECTION = 3000; // the characters Slack takes in one section
const PART = SECTION - 12; // and those of a part, with room for the marks that bold and code add
/** s in parts that Slack takes, cut at a line's end where there is one, or else at a space, and never in a
 * mark, an escaped character or an address: half an address is another one. Code goes on as code in the
 * next part. */
export const parts = (s) => {
  // An address that is most of a section has no place to cut near it.
  s = s.replace(/https?:\/\/([^\s`]{1500,})/g, (_, a) => `${a.slice(0, a.lastIndexOf('&', 100) > 94 ? 94 : 100)}… (an address too long to show)`);
  const out = [];
  for (let at = 0, open = false; at < s.length;) {
    let end = Math.min(at + PART, s.length);
    if (end < s.length) {
      const piece = s.slice(at, end), line = piece.lastIndexOf('\n'), space = piece.lastIndexOf(' ');
      if (line > PART / 2) end = at + line + 1;
      else if (Math.max(line, space) > 0) end = at + Math.max(line, space) + 1;
      else {
        const back = (from) => { if (from > 0) end = Math.min(end, at + from); };
        const address = s.lastIndexOf('http', end - 1) - at; // the last that begins before the cut
        if (address > piece.length - 1600) back(address);
        if (s[end] === '`') back(piece.length - /`*$/.exec(piece)[0].length);
        const amp = piece.lastIndexOf('&');
        if (amp > piece.length - 5 && !piece.slice(amp).includes(';')) back(amp);
        if (/[\uD800-\uDBFF]$/.test(s.slice(end - 1, end))) end--;
      }
    }
    const piece = s.slice(at, end), was = open;
    if (piece.split('```').length % 2 === 0) open = !open;
    const text = `${was ? '```\n' : ''}${piece.replace(/\n$/, '')}${open ? '\n```' : ''}`;
    if (text.trim()) out.push(text);
    at = end;
  }
  return out;
};

const isObject = (v) => v !== null && typeof v === 'object';
const some = (v, is) => isObject(v) && (is(v) || Object.values(v).some((x) => some(x, is)));
const dollar = (v) => some(v, (o) => Object.keys(o).some((k) => k.startsWith('$')));
/** Whether a condition is of the item at hand: a bare name in a template is of the item first. */
const ofItem = (v) => some(v, (o) => '$item' in o || '$index' in o || (typeof o.$words === 'string' && /\$\{[^/}]/.test(o.$words)));

/** Whether c is a condition that json-render works out: it takes one that asks nothing as one that holds. */
const asks = (c) => typeof c === 'boolean' || (Array.isArray(c) ? c.every(asks) : isObject(c)
  && ('$and' in c ? Array.isArray(c.$and) && c.$and.every(asks) : '$or' in c ? Array.isArray(c.$or) && c.$or.every(asks)
    : typeof c.$state === 'string' || typeof c.$item === 'string' || c.$index === true || isObject(c.$value)));

// WORDS WITH VALUES IN THEM ARE OURS TO WRITE and not json-render's, which reads one that is never closed
// for as long as it likes. `left` is how many may still be written; over is told when that ran out.
const words$ = (left, over) => ({ name: '$words', resolve: ({ $words: t }, ctx) => {
  if (left <= 0) { over(); return '…'; }
  const out = [];
  const add = (x) => { out.push(x.slice(0, left)); if ((left -= x.length + 1) <= 0) over(); return left > 0; };
  for (let at = 0; at < t.length && left > 0;) {
    const from = t.indexOf('${', at), to = from < 0 ? -1 : t.indexOf('}', from);
    if (to < 0) { add(t.slice(at)); break; }
    if (from > at) add(t.slice(at, from));
    if (to - from > LONGEST_PATH) throw new BadCard(`a path is over ${LONGEST_PATH} characters`);
    const path = t.slice(from + 2, to);
    let v = path.startsWith('/') || ctx.repeatItem === undefined ? undefined : getByPath(ctx.repeatItem, path);
    v ??= getByPath(ctx.stateModel, path.startsWith('/') ? path : `/${path}`);
    // A list is its members, and what has members of its own is only said to be there.
    const plain = (x) => (isObject(x) ? '…' : String(x ?? ''));
    if (Array.isArray(v)) for (let i = 0; i < v.length && add(`${i ? ', ' : ''}${plain(v[i])}`); i++);
    else add(plain(v));
    at = to + 1;
  }
  return out.join('');
} });
const ourWords = (v) => (Array.isArray(v) ? v.map(ourWords) : !isObject(v) ? v
  : typeof v.$template === 'string' ? { $words: v.$template } : Object.fromEntries(Object.entries(v).map(([k, x]) => [k, ourWords(x)])));

const LONGEST_PATH = 500; // characters: a path is read again for each time its part is drawn
const long = (o) => ['$state', '$item', 'statePath'].some((k) => typeof o[k] === 'string' && o[k].length > LONGEST_PATH);

/** The elements of a spec, with what a repeat asks of each of its list put on what it repeats. json-render
 * does so for a list, and for a list in a list asks it of the outer one: a reader takes it to be of the
 * inner, and would be shown as failed what is not. from is what each id is a copy of. */
function perItem(els) {
  const out = Object.create(null), from = Object.create(null);
  const split = (e) => {
    const all = e.visible === undefined ? [] : Array.isArray(e.visible) ? e.visible : isObject(e.visible) && '$and' in e.visible ? e.visible.$and : [e.visible];
    return e.repeat ? { own: all.filter((c) => !ofItem(c)), each: all.filter(ofItem) } : { own: all, each: [] };
  };
  const todo = [];
  const copy = (id, by, each) => {
    if (!isObject(els[id]) || !Object.hasOwn(els, id)) return id;
    let to = `${id}\0${by}`;
    if (!(to in from)) { from[to] = id; todo.push([to, id, each]); }
    return to;
  };
  for (const id of Object.keys(els)) { from[id] = id; todo.push([id, id, []]); }
  for (let i = 0; i < todo.length; i++) {
    const [to, id, asked] = todo[i], e = els[id];
    if (!isObject(e)) { out[to] = e; continue; }
    const { own, each } = split(e), all = [...asked, ...own];
    const { visible, ...rest } = e;
    out[to] = { ...rest, ...(all.length && { visible: { $and: all } }), ...(each.length && Array.isArray(e.children) && { children: e.children.map((c) => copy(c, id, each)) }) };
  }
  return { els: out, from };
}

/** A spec that depends on its state, with that worked out by json-render: no visible, no repeat and no
 * expression is left, and an element that is drawn more than once is there as often. over is told when
 * a list was cut. */
function settled(spec, over) {
  if (!Object.values(spec.elements).some((e) => e?.visible !== undefined || e?.repeat !== undefined || dollar(e?.props))) return spec;
  for (const [id, e] of Object.entries(spec.elements)) {
    if (e?.visible !== undefined && !asks(e.visible)) throw new BadCard('visible is not a condition', id);
    if (some(e, long)) throw new BadCard(`a path is over ${LONGEST_PATH} characters`, id);
    if (some([e?.props, e?.visible], (o) => '$words' in o)) throw new BadCard('there is no $words', id);
    if (some(e?.props, (o) => '$cond' in o && !asks(o.$cond))) throw new BadCard('$cond is not a condition', id);
  }
  const { els, from } = perItem(Object.fromEntries(Object.entries(spec.elements).map(([id, e]) => [id, isObject(e) ? { ...e, props: ourWords(readable(e.props, spec.state, over)), ...(e.visible !== undefined && { visible: ourWords(e.visible) }) } : e])));
  let got;
  // A list is drawn as far as a card goes. Only what is repeated is cut, so that what names a member of
  // the list itself still finds it.
  for (const most of [MOST_DRAWN, 100, 20, 4, 1]) {
    const state = isObject(spec.state) ? { ...spec.state } : {}, elements = {};
    let cutAny = false;
    for (const [id, e] of Object.entries(els)) {
      const list = typeof e?.repeat?.statePath === 'string' ? getByPath(spec.state, e.repeat.statePath) : undefined;
      elements[id] = e;
      if (!Array.isArray(list) || list.length <= most) continue;
      cutAny = true;
      const at = `\0${id}`;
      state[at] = list.slice(0, most);
      elements[id] = { ...e, repeat: { ...e.repeat, statePath: `/${at.replace(/~/g, '~0').replace(/\//g, '~1')}` } };
    }
    let words = false;
    // `strip`: what is bound to the state for somebody to change is shown as it stands.
    got = evaluateStaticSpec({ root: spec.root, state, elements }, { clientFeatures: 'strip', directives: [words$(MOST_WORDS, () => { words = true; })] });
    if (got.status === 'ok' || got.issue.code !== 'limit') { if (cutAny || words) over(); break; }
  }
  if (got.status === 'fatal') throw new BadCard(got.issue.code === 'limit' ? 'the card is too large to work out' : got.issue.message);
  if (!got.root) throw new BadCard('the card shows nothing: its root is not visible');
  const out = Object.create(null), times = new Map();
  const put = (n) => {
    const key = from[n.elementKey ?? n.issue?.elementKey] ?? n.elementKey ?? n.issue?.elementKey;
    if (n.status === 'error') throw new BadCard(n.issue.message + (n.issue.cause?.message ? `: ${n.issue.cause.message}` : ''), key);
    const nth = (times.get(key) ?? 0) + 1, id = `${key}\0${nth}`;
    times.set(key, nth);
    out[id] = { type: n.type, props: n.props };
    out[id].children = (n.children ?? []).map(put);
    if (n.children && !n.children.length && spec.elements[key].children?.length) out[id].none = true;
    return id;
  };
  return { root: put(got.root), elements: out };
}

/** Props with each list they take whole from the state cut to what json-render reads of one, 10,000 values. */
function readable(props, state, over) {
  if (!isObject(props)) return props;
  return Object.fromEntries(Object.entries(props).map(([k, v]) => {
    const list = isObject(v) && typeof v.$state === 'string' && v.$state.length <= LONGEST_PATH ? getByPath(state, v.$state) : undefined;
    if (!Array.isArray(list)) return [k, v];
    const most = Math.floor(9000 / (1 + (Array.isArray(list[0]) ? list[0].length : 1)));
    if (list.length > most) { over(); return [k, list.slice(0, most)]; }
    return [k, v];
  }));
}

const nameOf = (id) => id.split('\0')[0];
const at = (v, path) => path.reduce((o, k) => o?.[k], v);

/** An element's props, with words and lists over what they may be cut, and over told so. */
function fit(id, type, given, over) {
  let p = known[type].props.safeParse(given ?? {});
  if (!p.success && p.error.issues.some((i) => i.code === 'too_big')) {
    const to = structuredClone(given);
    for (const { code, path, maximum } of p.error.issues) {
      const was = at(to, path);
      if (code !== 'too_big' || !path.length || !(typeof was === 'string' || Array.isArray(was))) continue;
      at(to, path.slice(0, -1))[path.at(-1)] = typeof was === 'string' ? cut(was, Number(maximum)) : was.slice(0, Number(maximum));
      over();
    }
    p = known[type].props.safeParse(to);
  }
  if (!p.success) throw new BadCard(p.error.issues.map((i) => `${i.path.join('.') || type}: ${i.message}`).join('; '), nameOf(id));
  return p.data;
}

/** What of a spec is drawn, in the order it is read, with an id for each time: all of it, or as far as a
 * card goes. */
function within(spec, over) {
  const { root, elements: els } = spec, props = Object.create(null), size = Object.create(null);
  for (const [id, e] of Object.entries(els)) {
    if (!Object.hasOwn(known, e?.type)) throw new BadCard(`a card has no ${e?.type}; it has ${Object.keys(known).join(', ')}`, nameOf(id));
    if (e.children !== undefined && !(Array.isArray(e.children) && e.children.every((c) => typeof c === 'string'))) throw new BadCard('children is a list of ids', nameOf(id));
    props[id] = fit(id, e.type, e.props, over);
    size[id] = JSON.stringify(props[id]).length + (JSON.stringify(props[id]).match(/[&<>]/g)?.length ?? 0) * 4;
  }
  if (els[root]?.type !== 'Card') throw new BadCard('the root is not a Card');
  const out = Object.create(null), used = Object.create(null), above = new Set(), kept = Object.create(null);
  let parts = MOST_DRAWN, room = MOST_WORDS;
  const visit = (id) => {
    if (above.has(id)) throw new BadCard('it holds itself', nameOf(id));
    if (parts <= 0 || room <= 0) { over(); return []; }
    const name = `${id}\0\0${used[id] = (used[id] ?? 0) + 1}`;
    let p = props[id];
    if (size[id] > room) {
      over();
      if (els[id].type === 'Text') p = { ...p, content: cut(p.content, Math.max(Math.floor(room / 5), 1)) };
      else if (els[id].type === 'Table') p = { ...p, rows: p.rows.slice(0, Math.floor(p.rows.length * room / size[id])) };
      else { room = 0; return []; }
    }
    parts--; room -= size[id];
    out[name] = { type: els[id].type, children: [] };
    kept[name] = p;
    above.add(id);
    for (const c of els[id].children ?? []) {
      if (!Object.hasOwn(els, c) && !(c in els)) throw new BadCard(`it has no element ${c}`, nameOf(id));
      if (parts <= 0 || room <= 0) { over(); break; }
      out[name].children.push(...visit(c));
    }
    above.delete(id);
    return [name];
  };
  return { root: visit(root)[0], els: out, props: kept };
}

/** The Slack blocks of a spec, and the same in older blocks, or BadCard saying what is wrong with it. */
export function slack(spec) {
  if (typeof spec?.root !== 'string' || !isObject(spec.elements)) throw new BadCard('a card is {root, elements}');
  let more = false; // than is shown
  const over = () => { more = true; };
  if (!Object.hasOwn(spec.elements, spec.root)) throw new BadCard('the root is not a Card');
  const { root, els, props } = within(settled(spec, over), over);
  const own = (id) => els[id];

  const kids = (id, only) => own(id).children.map((c) => {
    if (only && !only.has(own(c).type)) throw new BadCard(`${own(id).type} cannot hold ${own(c).type}`, nameOf(c));
    return c;
  });
  /** s as it is said, in at most most characters. */
  const inside = (s, most) => {
    let t = plainly(s);
    while (t.length > most) { over(); s = cut(s, Math.max(Math.floor(s.length * most / t.length) - 1, 1)); t = plainly(s); }
    return t;
  };
  // The ids that stand for a Text whose words Slack does not take in one section.
  const split = Object.create(null), whole = (ids) => ids.flatMap((id) => split[id] ?? [id]), theirs = Object.create(null);
  for (const [id, e] of Object.entries(els)) {
    if (Object.hasOwn(ours, e.type)) continue;
    const p = e.type === 'LinkButton' ? goes(props[id]) : { ...props[id], ...Object.fromEntries((said[e.type] ?? []).map((k) => [k, k === 'content' ? plainly(props[id][k]) : inside(props[id][k], 990)])) };
    if (e.type === 'Text' && p.content.length > PART) {
      split[id] = parts(p.content).map((content, i) => { theirs[`\0${i} ${id}`] = { type: 'Text', props: { ...p, content }, children: [] }; return `\0${i} ${id}`; });
    } else theirs[id] = { type: e.type, props: p, children: e.children };
  }
  for (const e of Object.values(theirs)) e.children = whole(e.children);
  // A run of json-render's own elements, drawn as a card of nothing else.
  const draw = (ids, head = { title: null, subtitle: null }) => {
    const root = 'card';
    try {
      return cardToBlockKit(toCard({ root, elements: { ...theirs, [root]: { type: 'Card', props: head, children: whole(ids) } } }, { components: standard }));
    } catch (err) {
      throw new BadCard(err.message.replace(/\0+\d*/g, ''));
    }
  };

  let plans = 0, charts = 0;
  const make = {
    Steps(id, old) {
      const ids = kids(id, new Set(['Step']));
      if (!ids.length) return [];
      if (old || ids.length > MOST_TASKS || plans++) {
        const lines = ids.map((s) => { const p = props[s]; return `${stepMark[p.status]} ${p.url ? `<${new URL(p.url).href.replace(/[|>]/g, encodeURIComponent)}|${esc(p.title)}> (${hostOf(p.url)})` : esc(p.title)}${p.note ? ` — ${md(p.note)}` : ''}`; });
        const out = [];
        let text = `*${esc(props[id].title)}*`;
        for (const l of lines.flatMap((l) => (l.length > 2900 ? parts(l) : [l]))) if (text.length + l.length > 2900) { out.push(section(text)); text = l; } else text += `\n${l}`;
        return [...out, section(text)];
      }
      return [{ type: 'plan', title: props[id].title, tasks: ids.map((s, i) => {
        const p = props[s];
        return { task_id: `${i + 1}`, title: p.title, status: stepStatus[p.status], ...(p.note && { output: rich(p.note) }), ...(p.url && { sources: [{ type: 'url', url: p.url, text: new URL(p.url).hostname }] }) };
      }) }];
    },
    Stats(id, old) {
      return chunk(kids(id, new Set(['Stat'])), 6).flatMap((ids) => {
        const says = ids.map((s) => { const p = props[s]; return { type: 'mrkdwn', text: `${esc(p.label)}\n${p.tone ? `${mark[p.tone]} ` : ''}*${esc(p.value)}*` }; });
        const fields = { type: 'section', fields: says };
        if (old) return [fields];
        return [{ type: 'layout', label: ids.map((s) => `${props[s].label}: ${props[s].value}`).join(', ').slice(0, 150),
          rows: chunk(says, 3).map((r) => ({ items: r.map((text) => ({ block: { type: 'section', text } })) })), fallback: [fields] }];
      });
    },
    Callout(id) {
      const p = props[id];
      return parts(`${mark[p.tone]} ${p.title ? `*${esc(p.title)}*\n` : ''}${md(p.text)}`).map(section);
    },
    Panel(id, old, inPanel) {
      const p = props[id];
      const inner = many(kids(id), old, true);
      if (!inner.length) return [];
      if (old || inPanel) return [section(`*${esc(p.title)}*${p.subtitle ? `\n${esc(p.subtitle)}` : ''}`), ...inner];
      const boxes = chunk(inner, 10); // Slack's most in one
      return boxes.map((bs, i) => ({ type: 'container', title: plainText(cut(p.title, 130) + (i ? ` (${i + 1} of ${boxes.length})` : '')), ...(p.subtitle && { subtitle: plainText(p.subtitle) }),
        // A panel takes the plain table and not the one that sorts.
        child_blocks: bs.map((b) => (b.type === 'data_table' ? { type: 'table', rows: b.rows } : b)), is_collapsible: true, default_collapsed: p.collapsed ?? false }));
    },
    // json-render draws a Section of its own parts, and knows none of ours.
    Section(id, old, inPanel) { return many(kids(id), old, inPanel); },
  };
  function many(ids, old, inPanel) {
    const out = [];
    let run = [];
    const flush = () => { if (run.length) out.push(...draw(run)); run = []; };
    // Slack takes 25 buttons in a row, and 10 fields.
    const group = (type, of) => chunk(of, type === 'Fields' ? 10 : 25).forEach((children) => {
      const id = `${type}\0${children[0]}`;
      theirs[id] = { type, props: {}, children };
      run.push(id);
    });
    for (const id of ids) {
      if (own(id).type === 'Card') throw new BadCard('a Card is the root, and stands in nothing', nameOf(id));
      const { type } = own(id), text = old || (inPanel && asText.has(type));
      if (type === 'LinkButton' || type === 'Field') { group(type === 'Field' ? 'Fields' : 'Actions', [id]); continue; }
      if (type === 'Actions' || type === 'Fields') { group(type, kids(id)); continue; }
      if (type === 'Table') {
        const { headers, rows, ...p } = props[id];
        if (headers.length > MOST_COLUMNS) { flush(); out.push(...grid([headers, ...rows].map((r) => r.map(String)))); continue; }
        for (const part of rows.length ? chunk(rows, MOST_ROWS) : [rows]) {
          const to = `Table\0${Object.keys(theirs).length}`;
          theirs[to] = { type, props: { ...p, headers, rows: part }, children: [] };
          run.push(to);
        }
        continue;
      }
      if (!Object.hasOwn(ours, type) && type !== 'Section' && type !== 'Chart') { run.push(id); continue; }
      flush();
      if (type === 'Chart') out.push(...draw([id]).flatMap((b) => (b.type === 'data_visualization' && (text || charts++ >= MOST_CHARTS) ? simple(b) : [b])));
      else if (!make[type]) throw new BadCard(`a ${type} stands in ${type}s`, nameOf(id));
      else out.push(...make[type](id, text, inPanel));
    }
    flush();
    return out;
  }
  const { title, subtitle } = props[root];
  const head = title || subtitle ? draw([], { title: title ?? null, subtitle: subtitle ? inside(subtitle, 2900) : null }) : [];
  const ids = kids(root);
  const all = [[...head, ...many(ids, false)], [...head, ...many(ids, true)].flatMap(simple)].map((bs) => {
    let room = MOST_WORDS;
    const n = bs.findIndex((b) => (room -= JSON.stringify(b).length) < 0);
    if (n >= 0) over();
    return n < 0 ? bs : bs.slice(0, n);
  });
  const [blocks, plain] = all.map((bs) => quiet(more && bs.length ? [...bs, rest$] : bs));
  return { blocks, plain };
}
