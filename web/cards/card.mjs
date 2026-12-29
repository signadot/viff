// What a card may hold, and how a json-render spec becomes one. No network and no secrets.
//
// The standard components are json-render's own, drawn by its Slack adapter. Those in `ours` are
// viff's, for Slack blocks that the standard set does not reach: steps, facts in a row, a panel.
import { cardToBlockKit } from '@chat-adapter/slack/blocks';
import { standardComponentDefinitions, toCard } from '@json-render/chat';
import { evaluateVisibility, getByPath, resolvePropValue, resolveRepeatItemStatePath, resolveRepeatStatePath } from '@json-render/core';
import { z } from 'zod';

/** What is wrong with a card, and at which of its elements. */
export class BadCard extends Error {
  constructor(message, at) { super(at === undefined ? message : `${at}: ${message}`); this.at = at; }
}

// These bound what one card draws: an element may be listed many times, so the size of a spec does not. A
// CARD OVER THEM IS CUT AND SAYS SO, and is not refused. MOST_WORDS is what Slack takes in one message,
// as it counts it (weight). MOST_WORK is what is spent on finding out what to draw, in parts of conditions
// looked at.
const MOST_DRAWN = 500, MOST_WORDS = 200_000, MOST_WORK = 3_000_000;
// And these are what Slack takes of one kind (tried). What is over is drawn in older blocks.
const MOST_TASKS = 50, MOST_CHARTS = 2, MOST_ROWS = 99, MOST_COLUMNS = 20, MOST_CELLS = 10_000, ALL_CELLS = 20_000, LONGEST_URL = 3000;

/** How long v is as Slack counts it: its JSON with every character that is not ASCII written as \\uXXXX
 * (tried: 220 KB of English is taken and 58,000 characters of Chinese are not). */
const weight = (v) => { const s = JSON.stringify(v); return s.length + 5 * (s.match(/[^\x00-\x7f]/g)?.length ?? 0) + (s.match(/\//g)?.length ?? 0); };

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
  Card: { ...rest.Card, props: rest.Card.props.omit({ imageUrl: true }).extend({ title: z.string().max(150).nullish(), subtitle: words(3000).nullish() }).strict() },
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

/** A grid as text, for where Slack draws none: a section, or several, and none that spend is false for. A
 * column is lined up as far as WIDEST: each cell is as wide as the widest, and one long word would be paid
 * for in every row. */
const WIDEST = 40;
const grid = (rows, spend) => {
  const wide = rows[0].map((_, i) => rows.reduce((n, r) => Math.max(n, Math.min([...(r[i] ?? '')].length, WIDEST)), 0));
  const lines = [];
  for (const r of rows) {
    const line = esc(r.map((c, i) => c.padEnd(wide[i])).join('  ').trimEnd());
    if (!spend(weight(line))) break;
    lines.push(line);
  }
  return lines.length ? parts('```\n' + lines.join('\n') + '\n```').map(section) : [];
};
/** A chart as text. */
const chartAsText = ({ title, chart }, spend) => {
  const rows = chart.segments
    ? chart.segments.map((s) => [s.label, String(s.value)])
    : [[chart.xLabel ?? '', ...chart.series.map((s) => s.name)], ...chart.categories.map((c, i) => [c, ...chart.series.map((s) => String(s.values[i] ?? ''))])];
  return [...parts(`*${esc(title)}*`).map(section), ...grid(rows, spend)];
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
const goes = ({ label, url }, over) => {
  const to = `${hostOf(url)} ↗ `, most = 75 - to.length; // Slack's most in a button
  if (label.length > most) over();
  return { url, label: to + cut(label, most) };
};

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
const ofItem = (v) => some(v, (o) => '$item' in o || '$index' in o || (typeof o.$template === 'string' && /\$\{[^/}]/.test(o.$template)));

/** Whether c is a condition that json-render works out: it takes one that asks nothing as one that holds. */
const asks = (c) => typeof c === 'boolean' || (Array.isArray(c) ? c.every(asks) : isObject(c)
  && ('$and' in c ? Array.isArray(c.$and) && c.$and.every(asks) : '$or' in c ? Array.isArray(c.$or) && c.$or.every(asks)
    : typeof c.$state === 'string' || typeof c.$item === 'string' || c.$index === true || isObject(c.$value)));

const LONGEST_PATH = 500; // characters: a path is read again for each time its part is drawn

/** The words of a template. THEY ARE OURS TO WRITE and not json-render's, which reads one that is never
 * closed for as long as it likes. spend is told of each piece, and answers how much of it there is room for. */
function template(t, ctx, spend) {
  let out = '', full = false;
  const add = (x) => { const n = spend(x); out += x.slice(0, n); full = n < x.length; return !full; };
  for (let at = 0, to = 0; at < t.length && !full;) {
    const from = t.indexOf('${', at);
    if (from >= 0 && to < from + 2) to = t.indexOf('}', from);
    if (from < 0 || to < 0) { add(t.slice(at)); break; }
    if (from > at && !add(t.slice(at, from))) break;
    const path = t.slice(from + 2, to);
    if (!path || path.length > LONGEST_PATH) { add('${'); at = from + 2; continue; } // which names nothing
    let v = path.startsWith('/') || ctx.repeatItem === undefined ? undefined : getByPath(ctx.repeatItem, path);
    v ??= getByPath(ctx.stateModel, path.startsWith('/') ? path : `/${path}`);
    // A list is its members, and what has members of its own is only said to be there.
    const plain = (x) => (isObject(x) ? '…' : String(x ?? ''));
    if (Array.isArray(v)) for (let i = 0; i < v.length && add(`${i ? ', ' : ''}${plain(v[i])}`); i++);
    else add(plain(v));
    at = to + 1;
  }
  return out;
}

/** v with each expression in it worked out, by json-render but for words. One that a message has nothing
 * to change with, $bindState, is what it stands at. */
function worked(v, ctx, spend) {
  if (Array.isArray(v)) return v.map((x) => worked(x, ctx, spend));
  if (!isObject(v)) return v;
  if (typeof v.$template === 'string') return template(v.$template, ctx, spend);
  if ('$cond' in v) return worked(holds(v.$cond, ctx, spend) ? v.$then : v.$else, ctx, spend);
  // Only what json-render reads whole: it would read the templates in anything else, and slowly.
  if (['$state', '$item', '$bindState', '$bindItem'].some((k) => typeof v[k] === 'string') || v.$index === true) return resolvePropValue(v, ctx);
  return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, worked(x, ctx, spend)]));
}
const hasWords = new WeakMap();
const holds = (c, ctx, spend) => {
  if (!isObject(c)) return evaluateVisibility(c, ctx);
  if (!hasWords.has(c)) hasWords.set(c, some(c, (o) => '$template' in o));
  const write = (v) => (Array.isArray(v) ? v.map(write) : !isObject(v) ? v
    : typeof v.$template === 'string' ? template(v.$template, ctx, spend) : Object.fromEntries(Object.entries(v).map(([k, x]) => [k, write(x)])));
  return evaluateVisibility(hasWords.get(c) ? write(c) : c, ctx);
};
/** How much there is in v to look at. */
const count = (v) => (typeof v === 'string' ? 1 + v.length / 10 : isObject(v) ? Object.values(v).reduce((n, x) => n + count(x), 1) : 1);

const at = (v, path) => path.reduce((o, k) => o?.[k], v);

/** An element's props, with words and lists over what they may be cut, and over told so. */
function fit(id, type, given, over) {
  // An address is never cut: half of one is another one.
  if (typeof given?.url === 'string' && given.url.length > LONGEST_URL) {
    over();
    if (type === 'LinkButton') return null;
    given = { ...given, url: undefined };
  }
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
  if (!p.success) throw new BadCard(p.error.issues.map((i) => `${i.path.join('.') || type}: ${i.message}`).join('; '), id);
  return p.data;
}

/** What holds others and is nothing without them. */
const HOLDS = new Set(['Section', 'Steps', 'Stats', 'Panel', 'Fields', 'Actions']);

/** What of a spec is drawn, in the order it is read, with an id for each time: all of it, or as far as a
 * card goes. visible and repeat are followed here, and nothing is left of them, nor of an expression.
 *
 * WHAT DOES NOT SHOW TAKES NO ROOM, so that a list is cut after what is asked of its items and not
 * before, or the one test that failed would be cut for those that passed. over is told of a part that
 * would have been shown, and of no other. What visible asks of an item is, for a list in a list, of the
 * inner one's, as it reads; json-render asks it of the outer's, and pkg/card does as here. */
function drawn(spec, over) {
  const els = spec.elements, about = Object.create(null);
  for (const [id, e] of Object.entries(els)) {
    const bad = (why) => { throw new BadCard(why, id); };
    if (!isObject(e) || !Object.hasOwn(known, e.type)) bad(`a card has no ${e?.type}; it has ${Object.keys(known).join(', ')}`);
    if (e.children !== undefined && !(Array.isArray(e.children) && e.children.every((c) => typeof c === 'string'))) bad('children is a list of ids');
    if (e.visible !== undefined && !asks(e.visible)) bad('visible is not a condition');
    const { repeat } = e, list = repeat?.statePath;
    if (repeat !== undefined && !(typeof list === 'string' || typeof list?.$item === 'string')) bad('repeat has no statePath');
    if (some([e.props, e.visible, repeat], (o) => ['$state', '$item', '$bindState', '$bindItem', 'statePath'].some((k) => typeof o[k] === 'string' && o[k].length > LONGEST_PATH))) bad(`a path is over ${LONGEST_PATH} characters`);
    if (some(e.props, (o) => '$cond' in o && !asks(o.$cond))) bad('$cond is not a condition');
    if (some([e.props, e.visible], (o) => '$computed' in o)) bad('$computed is a function, and a card holds none');
    const all = e.visible === undefined ? [] : Array.isArray(e.visible) ? e.visible : isObject(e.visible) && '$and' in e.visible ? e.visible.$and : [e.visible];
    const a = about[id] = { own: repeat ? all.filter((c) => !ofItem(c)) : all, each: repeat ? all.filter(ofItem) : [], moves: dollar(e.props), work: count(e.props) };
    a.asked = 1 + count(a.own);
    a.itemAsked = 1 + count(a.each);
    if (!a.moves) a.props = fit(id, e.type, e.props, () => { a.cut = true; });
  }
  if (els[spec.root].type !== 'Card') throw new BadCard('the root is not a Card');

  const out = Object.create(null), kept = Object.create(null), used = Object.create(null), above = new Set();
  let left = MOST_DRAWN, room = MOST_WORDS, work = MOST_WORK, full = false, done = false;
  const stop = () => { full = done = true; over(); }; // done: what is not shown is known to be something
  const worth = (n) => { if ((work -= n) < 0 && !done) stop(); return !done; };
  const quietly = (x) => { work -= x.length; return work > 0 ? x.length : 0; };
  const visit = (id, ctx) => {
    if (!Object.hasOwn(about, id)) throw new BadCard(`it has no element ${id}`, [...above].at(-1));
    if (above.has(id)) throw new BadCard('it holds itself', id);
    const e = els[id], a = about[id];
    if (!worth(a.asked) || !a.own.every((c) => holds(c, ctx, quietly)) || !worth(0)) return [];
    const unseen = full; // there is no room for it: it is looked through for something that would show
    if (unseen && !HOLDS.has(e.type)) { stop(); return []; }
    let name;
    if (!unseen) {
      let props = a.props, short = false;
      if (a.moves) {
        if (!worth(a.work)) return [];
        const spend = (x) => { const n = Math.min(x.length, Math.max(room, 0)); room -= n; short ||= n < x.length; return n; };
        const was = room, got = worked(e.props, ctx, spend);
        room = was; // it is counted as it is drawn
        if (short && !('content' in got || e.type === 'Callout')) { stop(); return []; }
        props = fit(id, e.type, got, over);
      } else if (a.cut) over();
      if (!props) return [];
      let size = weight(props) + 4 * (JSON.stringify(props).match(/[&<>]/g)?.length ?? 0);
      if (short || size > room) {
        over(); full = true;
        const long = { Text: 'content', Callout: 'text' }[e.type];
        if (long) props = { ...props, [long]: cut(props[long], Math.max(Math.floor(props[long].length * Math.min(1, room / size) * 0.95), 1)) };
        else if (e.type === 'Table') props = { ...props, rows: props.rows.slice(0, Math.floor(props.rows.length * Math.max(room, 0) / size)) };
        else { stop(); return []; }
      }
      room -= size;
      if (--left <= 0 || room <= 0) full = true;
      name = `${id}\0${used[id] = (used[id] ?? 0) + 1}`;
      out[name] = { type: e.type, children: [] };
      kept[name] = props;
    }
    above.add(id);
    const children = (ctx) => { for (const c of e.children ?? []) { if (done) return; const ids = visit(c, ctx); if (name) out[name].children.push(...ids); } };
    if (!e.repeat) children(ctx);
    else {
      const path = resolveRepeatStatePath(e.repeat.statePath, ctx.repeatBasePath);
      if (!path) throw new BadCard('it repeats a list of an item, and is in no list', id);
      const list = getByPath(ctx.stateModel, path) ?? [];
      if (!Array.isArray(list)) throw new BadCard('what it repeats is not a list', id);
      for (let i = 0; i < list.length && !done; i++) {
        const item = { ...ctx, repeatItem: list[i], repeatIndex: i, repeatBasePath: resolveRepeatItemStatePath(path, i) };
        if (worth(a.itemAsked) && a.each.every((c) => holds(c, item, quietly)) && worth(0)) children(item);
      }
    }
    above.delete(id);
    return name ? [name] : [];
  };
  const [root] = visit(spec.root, { stateModel: isObject(spec.state) ? spec.state : {} });
  if (!root) throw new BadCard('the card shows nothing: its root is not visible');
  return { root, els: out, props: kept };
}
const nameOf = (id) => id.split('\0')[0];

/** The Slack blocks of a spec, and the same in older blocks, or BadCard saying what is wrong with it. */
export function slack(spec) {
  if (typeof spec?.root !== 'string' || !isObject(spec.elements)) throw new BadCard('a card is {root, elements}');
  let more = false; // than is shown
  const over = () => { more = true; };
  if (!Object.hasOwn(spec.elements, spec.root)) throw new BadCard('the root is not a Card');
  const { root, els, props } = drawn(spec, over);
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
    const p = e.type === 'LinkButton' ? goes(props[id], over) : { ...props[id], ...Object.fromEntries((said[e.type] ?? []).map((k) => [k, k === 'content' ? plainly(props[id][k]) : inside(props[id][k], 990)])) };
    if (e.type === 'Text' && p.content.length > PART) {
      split[id] = parts(p.content).map((content, i) => { theirs[`\0${i} ${id}`] = { type: 'Text', props: { ...p, content }, children: [] }; return `\0${i} ${id}`; });
    } else theirs[id] = { type: e.type, props: p, children: e.children };
  }
  for (const e of Object.values(theirs)) e.children = whole(e.children);
  // A run of json-render's own elements, drawn as a card of nothing else.
  const draw = (ids, head = { title: null, subtitle: null }) => {
    const root = 'card';
    try {
      return cardToBlockKit(toCard({ root, elements: { ...theirs, [root]: { type: 'Card', props: head, children: whole(ids) } } }, { components: standard }), { maxBlocks: Infinity });
    } catch (err) {
      throw new BadCard(err.message.replace(/\0+\d*/g, ''));
    }
  };

  /** A step's title as a link. One too long to stand in a section is said to be there. */
  const linked = ({ url, title }) => {
    const to = new URL(url).href.replace(/[|>]/g, encodeURIComponent);
    return to.length > 1400 ? `${esc(title)} (${hostOf(url)}: a link too long to show here)` : `<${to}|${esc(title)}> (${hostOf(url)})`;
  };

  let plans = 0, charts = 0, room = MOST_WORDS, cells = 0; // characters, of all the tables
  let short = false; // whether this drawing alone is cut: the other may be whole
  /** Whether there is room for n more of a table, whose columns and headers cost more than its words. */
  const spend = (n) => { if ((room -= n) < 0) short = true; return room >= 0; };
  /** A table in as many as Slack takes it in, each with the headers, or as text where one row is too much. */
  const table = ({ headers, rows, ...p }, old) => {
    const long = (r) => r.reduce((n, c) => n + c.length, 0), head = long(headers);
    if (old || headers.length > MOST_COLUMNS || rows.some((r) => head + long(r) > MOST_CELLS)) return grid([headers, ...rows], spend);
    const to = [];
    let part = [], n = head, from = 0; // the first row that is in no table yet
    // Slack takes ALL_CELLS in the tables of a message together, and what is over is text.
    const flush = () => {
      if (cells + n > ALL_CELLS) { to.push(...grid([headers, ...rows.slice(from)], spend)); return false; }
      cells += n; from += part.length;
      const id = `Table\0\0${Object.keys(theirs).length}`;
      theirs[id] = { type: 'Table', props: { ...p, headers, rows: part }, children: [] };
      const bs = draw([id]);
      if (!spend(weight(bs))) return false;
      to.push(...bs);
      part = []; n = head;
      return true;
    };
    for (const r of rows) {
      if ((part.length === MOST_ROWS || n + long(r) > MOST_CELLS) && !flush()) return to;
      part.push(r); n += long(r);
    }
    if (part.length || !rows.length) flush();
    return to;
  };
  const make = {
    Steps(id, old) {
      const ids = kids(id, new Set(['Step']));
      if (!ids.length) return [];
      if (old || ids.length > MOST_TASKS || plans++) {
        const lines = ids.map((s) => { const p = props[s]; return `${stepMark[p.status]} ${p.url ? linked(p) : esc(p.title)}${p.note ? ` — ${md(p.note)}` : ''}`; });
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
      return boxes.map((bs, i) => ({ type: 'container', title: plainText(i ? `${cut(p.title, 130)} (${i + 1} of ${boxes.length})` : p.title), ...(p.subtitle && { subtitle: plainText(p.subtitle) }),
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
      if (type === 'Table') { flush(); out.push(...table({ ...props[id], headers: props[id].headers.map(String), rows: props[id].rows.map((r) => r.map(String)) }, old)); continue; }
      if (!Object.hasOwn(ours, type) && type !== 'Section' && type !== 'Chart') { run.push(id); continue; }
      flush();
      if (type === 'Chart') {
        // The adapter draws one that Slack would not take as text that is cut, so its words are ours.
        const bs = text || charts >= MOST_CHARTS ? [] : draw([id]);
        if (bs[0]?.type === 'data_visualization') { charts++; out.push(...bs); } else out.push(...chartAsText(props[id], spend));
      }
      else if (!make[type]) throw new BadCard(`a ${type} stands in ${type}s`, nameOf(id));
      else out.push(...make[type](id, text, inPanel));
    }
    flush();
    return out;
  }
  const { title, subtitle } = props[root];
  const head = title || subtitle ? draw([], { title: title ?? null, subtitle: subtitle ? inside(subtitle, 2900) : null }) : [];
  const ids = kids(root);
  const all = [false, true].map((old) => {
    room = MOST_WORDS; cells = 0; short = false;
    const bs = [...head, ...many(ids, old)];
    let left = MOST_WORDS;
    const n = bs.findIndex((b) => (left -= weight(b)) < 0);
    return { bs: n < 0 ? bs : bs.slice(0, n), short: short || n >= 0 };
  });
  const [blocks, plain] = all.map(({ bs, short }) => quiet((more || short) && bs.length ? [...bs, rest$] : bs));
  return { blocks, plain };
}
