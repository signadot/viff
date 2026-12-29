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

// These bound what one card draws. An element may be listed many times, itself included, so the size of
// a spec does not.
const MOST_DRAWN = 500, MOST_WORDS = 256 << 10;

// A model writes a card, so parts of the standard set are left out. A Button: what answers a
// question is laid by the iod from the question's own options, or a model could write "Hold" on
// `proceed`. An image, the Card's own included: Slack fetches its url, which would carry out
// whatever a model put in it.
const { Button, Image, ...rest } = standardComponentDefinitions;
const https = z.url({ protocol: /^https$/ });
const { value: fieldValue } = rest.Field.props.shape;
const standard = { ...rest,
  // Words as long as Slack takes them, so that none are cut without a word said. A Text may be longer: it
  // is sent in parts (parts).
  Card: { ...rest.Card, props: rest.Card.props.omit({ imageUrl: true }).extend({ subtitle: z.string().max(3000).nullish() }).strict() },
  Text: { ...rest.Text, props: rest.Text.props.extend({ content: z.string().min(1) }) },
  Field: { ...rest.Field, props: rest.Field.props.extend({ label: z.string().min(1).max(2000), value: fieldValue.refine((v) => v.length <= 2000, 'at most 2000 characters') }) },
  Actions: { ...rest.Actions, description: 'Row of LinkButton elements.' },
  LinkButton: { ...rest.LinkButton, description: 'A button that opens an https URL.', props: z.object({ label: z.string().min(1).max(75), url: https }).strict() },
};

const words = (most) => z.string().min(1).max(most);
const maybe = (t) => t.nullish();
const tone = z.enum(['good', 'warn', 'bad', 'info']);

const ours = {
  Steps: {
    props: z.object({ title: words(150) }).strict(),
    slots: ['default'],
    description: 'Progress through a process, each step with its status. Children are Step elements, in order, at most 50.',
    example: { title: 'Releasing v1.2.0' },
  },
  Step: {
    props: z.object({ title: words(150), status: z.enum(['waiting', 'running', 'done', 'failed']), note: maybe(words(500)), url: maybe(https) }).strict(),
    slots: [],
    description: 'One step of Steps. note is a short sentence on it, url an https link to its detail.',
    example: { title: 'Run the tests', status: 'done', note: '412 passed' },
  },
  Stats: {
    props: z.object({}).strict(),
    slots: ['default'],
    description: 'Short facts side by side. Children are Stat elements, 2 to 6; use it for the numbers that matter.',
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
    description: 'A box with a title that folds. Put detail few people need in it, collapsed. It holds Text, Fields, Table, Divider, Stats and Callout.',
    example: { title: 'What changed', collapsed: true },
  },
  Callout: {
    props: z.object({ tone, title: maybe(words(150)), text: words(1000) }).strict(),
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
  words of a number, and takes no list.
- Never write a button that answers or decides something: viff adds those itself.
- Steps, Stats, Panel and Callout are children of the Card, and Stats and Callout may be in a Panel. A Chart is a child of the Card only.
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
const inPanel = new Set(['Text', 'Fields', 'Table', 'Divider', 'Stats', 'Callout', 'Section', 'Actions']);

const chunk = (xs, n) => Array.from({ length: Math.ceil(xs.length / n) }, (_, i) => xs.slice(i * n, i * n + n));

/** A grid as text, for where Slack draws none. */
const grid = (rows) => {
  const wide = rows[0].map((_, i) => Math.max(...rows.map((r) => [...(r[i] ?? '')].length)));
  const text = rows.map((r) => r.map((c, i) => c.padEnd(wide[i])).join('  ').trimEnd()).join('\n');
  return section('```' + esc(text.length > 2800 ? `${text.slice(0, 2800)}\n…` : text) + '```');
};
const cell = (c) => c.text ?? '';

/** The same blocks in only those Slack has always had. */
const simple = (b) => {
  if (b.type === 'data_table' || b.type === 'table') return grid(b.rows.map((r) => r.map(cell)));
  if (b.type !== 'data_visualization') return b;
  const { chart, title } = b;
  const rows = chart.segments
    ? chart.segments.map((s) => [s.label, String(s.value)])
    : [['', ...chart.series.map((s) => s.name)], ...chart.axis_config.categories.map((c, i) => [c, ...chart.series.map((s) => String(s.data[i].value))])];
  const g = grid(rows);
  return section(`*${esc(title)}*\n${g.text.text}`);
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
const ofItem = (v) => some(v, (o) => '$item' in o || '$index' in o);

/** Whether c is a condition that json-render works out: it takes one that asks nothing as one that holds. */
const asks = (c) => typeof c === 'boolean' || (Array.isArray(c) ? c.every(asks) : isObject(c)
  && ('$and' in c ? Array.isArray(c.$and) && c.$and.every(asks) : '$or' in c ? Array.isArray(c.$or) && c.$or.every(asks)
    : typeof c.$state === 'string' || typeof c.$item === 'string' || c.$index === true || isObject(c.$value)));

// WORDS WITH VALUES IN THEM ARE OURS TO WRITE and not json-render's, which writes a list out whole, and
// reads one that is never closed for as long as it likes. `words` is how many may still be written.
const words$ = (left) => ({ name: '$words', resolve: ({ $words: t }, ctx) => {
  const out = [];
  const add = (x) => { if ((left -= x.length + 1) < 0) throw new BadCard(`the card is too large: it takes ${MOST_WORDS >> 10} KB of words`); out.push(x); };
  for (let at = 0; at < t.length;) {
    const from = t.indexOf('${', at), to = from < 0 ? -1 : t.indexOf('}', from);
    if (to < 0) { add(t.slice(at)); break; }
    if (from > at) add(t.slice(at, from));
    if (to - from > LONGEST_PATH) throw new BadCard(`a path is over ${LONGEST_PATH} characters`);
    const path = t.slice(from + 2, to);
    let v = path.startsWith('/') || ctx.repeatItem === undefined ? undefined : getByPath(ctx.repeatItem, path);
    v ??= getByPath(ctx.stateModel, path.startsWith('/') ? path : `/${path}`);
    if (isObject(v)) throw new BadCard(`$template names ${cut(path, 60)}, which is a list or an object: name what is in it`);
    add(String(v ?? ''));
    at = to + 1;
  }
  return out.join('');
} });
const ourWords = (v) => (Array.isArray(v) ? v.map(ourWords) : !isObject(v) ? v
  : typeof v.$template === 'string' ? { $words: v.$template } : Object.fromEntries(Object.entries(v).map(([k, x]) => [k, ourWords(x)])));

const LONGEST_PATH = 500; // characters: a path is read again for each time its part is drawn
const long = (o) => ['$state', '$item', 'statePath'].some((k) => typeof o[k] === 'string' && o[k].length > LONGEST_PATH);

const HOLDS = new Set(['Steps', 'Stats', 'Panel', 'Fields', 'Section', 'Actions']);

/** A spec that depends on its state, with that worked out by json-render: no visible, no repeat and no
 * expression is left, an element that is drawn more than once is there as often, and one that was to hold
 * others and holds none is not there. */
function settled(spec) {
  const els = spec.elements;
  if (!Object.values(els).some((e) => e?.visible !== undefined || e?.repeat !== undefined || dollar(e?.props))) return spec;
  for (const [id, e] of Object.entries(els)) {
    if (e?.visible !== undefined && !asks(e.visible)) throw new BadCard('visible is not a condition', id);
    if (some(e?.visible, (o) => '$template' in o)) throw new BadCard('visible compares values, and takes no $template', id);
    if (some(e?.visible, long) || some(e?.props, long) || some(e?.repeat, long)) throw new BadCard(`a path is over ${LONGEST_PATH} characters`, id);
    if (some(e?.props, (o) => '$words' in o)) throw new BadCard('there is no $words', id);
    if (some(e?.props, (o) => '$cond' in o && !asks(o.$cond))) throw new BadCard('$cond is not a condition', id);
  }
  // Of a list in a list, json-render asks `visible` of the outer one, and a reader would take it to be of
  // the inner: what is shown as failed would be what is not.
  const seen = new Set();
  for (const todo = [[spec.root, false]]; todo.length;) {
    const [id, inside] = todo.pop(), e = Object.hasOwn(els, id) ? els[id] : undefined;
    if (!e || seen.has(`${inside} ${id}`)) continue;
    seen.add(`${inside} ${id}`);
    if (inside && e.repeat && ofItem(e.visible)) throw new BadCard('a repeat in a repeat takes no visible of $item: put it on what is repeated', id);
    if (Array.isArray(e.children)) for (const c of e.children) if (typeof c === 'string') todo.push([c, inside || !!e.repeat]);
  }
  const read = { ...spec, elements: Object.fromEntries(Object.entries(els).map(([id, e]) => [id, isObject(e) ? { ...e, props: ourWords(e.props) } : e])) };
  const got = evaluateStaticSpec(read, { maxNodes: MOST_DRAWN, clientFeatures: 'error', directives: [words$(MOST_WORDS)] });
  if (got.status === 'fatal') throw new BadCard(got.issue.code === 'limit' ? `the card is too large: it takes ${MOST_DRAWN} parts` : got.issue.message);
  if (!got.root) throw new BadCard('the card shows nothing: its root is not visible');
  const out = Object.create(null), times = new Map();
  const free = (id) => {
    if (!(id in out)) return id;
    for (;;) { const n = (times.get(id) ?? 1) + 1, to = `${id}-${n}`; times.set(id, n); if (!(to in out) && !Object.hasOwn(els, to)) return to; }
  };
  const put = (n) => {
    if (n.status === 'error') throw new BadCard(n.issue.message + (n.issue.cause?.message ? `: ${n.issue.cause.message}` : ''), n.issue.elementKey);
    const id = free(n.elementKey), e = { type: n.type, props: n.props, children: [] };
    out[id] = e;
    e.children = (n.children ?? []).flatMap(put);
    if (HOLDS.has(n.type) && !e.children.length && els[n.elementKey].children?.length) { delete out[id]; return []; }
    return [id];
  };
  return { root: put(got.root)[0], elements: Object.fromEntries(Object.entries(out)) };
}

/** The Slack blocks of a spec, and the same in older blocks, or BadCard saying what is wrong with it. */
export function slack(spec) {
  if (typeof spec?.root !== 'string' || spec.elements === null || typeof spec.elements !== 'object') throw new BadCard('a card is {root, elements}');
  spec = settled(spec);
  const els = spec.elements;
  const own = (id) => (Object.hasOwn(els, id) ? els[id] : undefined);
  const props = Object.create(null);
  for (const [id, e] of Object.entries(els)) {
    if (!Object.hasOwn(known, e?.type)) throw new BadCard(`a card has no ${e?.type}; it has ${Object.keys(known).join(', ')}`, id);
    if (e.children !== undefined && !(Array.isArray(e.children) && e.children.every((c) => typeof c === 'string'))) throw new BadCard('children is a list of ids', id);
    const p = known[e.type].props.safeParse(e.props ?? {});
    if (!p.success) throw new BadCard(p.error.issues.map((i) => `${i.path.join('.') || e.type}: ${i.message}`).join('; '), id);
    props[id] = p.data;
  }
  if (own(spec.root)?.type !== 'Card') throw new BadCard('the root is not a Card');
  let drawn = 0, size = 0;
  const sizes = Object.fromEntries(Object.entries(props).map(([id, p]) => [id, JSON.stringify(p).length]));
  for (const todo = [spec.root]; todo.length;) {
    const id = todo.pop();
    if (!own(id)) continue; // said below, by whom it is a child of
    if (++drawn > MOST_DRAWN || (size += sizes[id]) > MOST_WORDS) throw new BadCard(`the card is too large: it takes ${MOST_DRAWN} parts and ${MOST_WORDS >> 10} KB of words`);
    for (const c of own(id).children ?? []) todo.push(c);
    if (todo.length > MOST_DRAWN) throw new BadCard(`the card is too large: it takes ${MOST_DRAWN} parts`);
  }

  const kids = (id, only) => (own(id).children ?? []).map((c) => {
    const e = own(c);
    if (!e) throw new BadCard(`it has no element ${c}`, id);
    if (only && !only.has(e.type)) throw new BadCard(`${own(id).type} cannot hold ${e.type}`, c);
    return c;
  });
  // The ids that stand for a Text whose words Slack does not take in one section.
  const split = Object.create(null), whole = (ids) => ids.flatMap((id) => split[id] ?? [id]), theirs = Object.create(null);
  for (const [id, e] of Object.entries(els)) {
    if (Object.hasOwn(ours, e.type)) continue;
    const p = e.type === 'LinkButton' ? goes(props[id]) : { ...props[id], ...Object.fromEntries((said[e.type] ?? []).map((k) => [k, plainly(props[id][k])])) };
    if (e.type === 'Text' && p.content.length > PART) {
      split[id] = parts(p.content).map((content, i) => { theirs[`\0${i} ${id}`] = { type: 'Text', props: { ...p, content }, children: [] }; return `\0${i} ${id}`; });
    } else theirs[id] = { type: e.type, props: p, children: e.children ?? [] };
  }
  for (const e of Object.values(theirs)) e.children = whole(e.children);
  // A run of json-render's own elements, drawn as a card of nothing else.
  const draw = (ids, head = { title: null, subtitle: null }) => {
    const root = '\0card';
    try {
      return cardToBlockKit(toCard({ root, elements: { ...theirs, [root]: { type: 'Card', props: head, children: whole(ids) } } }, { components: standard }));
    } catch (err) {
      throw new BadCard(err.message);
    }
  };

  const make = {
    Steps(id, old) {
      const ids = kids(id, new Set(['Step']));
      if (!ids.length || ids.length > 50) throw new BadCard('Steps takes 1 to 50 steps', id);
      if (old) {
        const lines = ids.map((s) => { const p = props[s]; return `${stepMark[p.status]} ${p.url ? `<${new URL(p.url).href.replace(/[|>]/g, encodeURIComponent)}|${esc(p.title)}> (${hostOf(p.url)})` : esc(p.title)}${p.note ? ` — ${md(p.note)}` : ''}`; });
        const out = [];
        let text = `*${esc(props[id].title)}*`;
        for (const l of lines) if (text.length + l.length > 2900) { out.push(section(text)); text = l; } else text += `\n${l}`;
        return [...out, section(text)];
      }
      return [{ type: 'plan', title: props[id].title, tasks: ids.map((s) => {
        const p = props[s];
        return { task_id: s, title: p.title, status: stepStatus[p.status], ...(p.note && { output: rich(p.note) }), ...(p.url && { sources: [{ type: 'url', url: p.url, text: new URL(p.url).hostname }] }) };
      }) }];
    },
    Stats(id, old) {
      const ids = kids(id, new Set(['Stat']));
      if (ids.length < 1 || ids.length > 6) throw new BadCard('Stats takes 1 to 6 facts', id);
      const says = ids.map((s) => { const p = props[s]; return { type: 'mrkdwn', text: `${esc(p.label)}\n${p.tone ? `${mark[p.tone]} ` : ''}*${esc(p.value)}*` }; });
      const fields = { type: 'section', fields: says };
      if (old) return [fields];
      return [{ type: 'layout', label: ids.map((s) => `${props[s].label}: ${props[s].value}`).join(', ').slice(0, 150),
        rows: chunk(says, 3).map((r) => ({ items: r.map((text) => ({ block: { type: 'section', text } })) })), fallback: [fields] }];
    },
    Callout(id) {
      const p = props[id];
      return [section(`${mark[p.tone]} ${p.title ? `*${esc(p.title)}*\n` : ''}${md(p.text)}`)];
    },
    Panel(id, old) {
      const p = props[id];
      const inner = many(kids(id, inPanel), old);
      if (old) return [section(`*${esc(p.title)}*${p.subtitle ? `\n${esc(p.subtitle)}` : ''}`), ...inner];
      if (!inner.length || inner.length > 10) throw new BadCard(`a Panel takes 1 to 10 blocks, and this is ${inner.length}`, id);
      return [{ type: 'container', title: plainText(p.title), ...(p.subtitle && { subtitle: plainText(p.subtitle) }),
        // A panel takes the plain table and not the one that sorts.
        child_blocks: inner.map((b) => (b.type === 'data_table' ? { type: 'table', rows: b.rows } : b)), is_collapsible: true, default_collapsed: p.collapsed ?? false }];
    },
  };
  function many(ids, old) {
    const out = [];
    let run = [];
    const flush = () => { if (run.length) out.push(...draw(run)); run = []; };
    for (const id of ids) {
      const { type } = own(id);
      if (!Object.hasOwn(ours, type)) { run.push(id); continue; }
      if (!make[type]) throw new BadCard(`a ${type} stands in ${type}s`, id);
      flush();
      out.push(...make[type](id, old));
    }
    flush();
    return out;
  }
  const { title, subtitle } = props[spec.root];
  const head = title || subtitle ? draw([], { title: title ?? null, subtitle: plainly(subtitle) ?? null }) : [];
  const ids = kids(spec.root);
  return { blocks: quiet([...head, ...many(ids, false)]), plain: quiet([...head, ...many(ids, true)].map(simple)) };
}
