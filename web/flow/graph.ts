// What the page works out from the graph `viff view` sends. Nothing here draws.
export type Kind = 'start' | 'rule' | 'question' | 'task' | 'end';
export interface GNode {
  ID: string; Kind: Kind; Charter: string; Rule: string; Title: string; About: string; Pose: string;
  Who: string[] | null; Runs: string; Body: string; When: string; Writes: string; Subject: string;
}
export interface GEdge { From: string; To: string; On: string; Says: string; If: string; Writes: string }
export interface Step { status: string; at?: string; by?: string; pose?: string; err?: string; end?: string; answers?: { option: string; command: string }[] }
export interface Run { subject: string; last: string; steps: Record<string, Step>; facts?: [string, string][] }
export interface View { from: string; live: boolean; nodes: GNode[]; edges: GEdge[]; runs: Run[] }

const GOOD = new Set(['', 'yes', 'done']);
export const isGood = (e: GEdge) => GOOD.has(e.On);
export const edgeID = (e: GEdge) => [e.From, e.On, e.To, e.If].join('|');

/** The words of a question before it is asked: an expression is shown by the last name in it. */
export const blanks = (pose: string) =>
  pose.replace(/\$\[([^\]]*)\]/g, (_, x: string) => `‹${x.trim().split(/[.\s]+/).filter(Boolean).pop() ?? x}›`);

/** A question is named by what it asks, up to its question mark; the rest by its title. */
export const nodeName = (n: GNode, step?: Step) => {
  if (n.Kind === 'question') return (step?.pose || blanks(n.Pose)).match(/^[^?]*\?/)?.[0].replace(/\s+/g, ' ') ?? n.Title;
  return n.Kind === 'end' ? ending(n.Title) : n.Title;
};

/** An ending is named by its outcome, or by what it writes besides the stage. */
const ending = (writes: string) => {
  const all = writes.split(' · '), outcome = all.find((w) => w.startsWith('outcome: '));
  const rest = all.filter((w) => !w.startsWith('stage: '));
  const s = outcome ? outcome.slice(9) : (rest.length ? rest : all).join(', ');
  return s.charAt(0).toUpperCase() + s.slice(1);
};

/** One charter of a view, and the steps of others that lead into it or that it leads to. */
export function partOf(view: View, charter: string): View {
  const own = new Set(view.nodes.filter((n) => n.Charter === charter).map((n) => n.ID));
  const edges = view.edges.filter((e) => own.has(e.From) || own.has(e.To));
  const ids = new Set([...own, ...edges.flatMap((e) => [e.From, e.To])]);
  return { ...view, nodes: view.nodes.filter((n) => ids.has(n.ID)), edges, runs: view.runs.filter((r) => Object.keys(r.steps).some((id) => own.has(id))) };
}

/** Where a flow can start, the longest way first: that one is the main line. What nothing here leads
 * to is a start too, such as the step of another charter that leads here. */
export function startsOf(view: View): string[] {
  const led = new Set(view.edges.map((e) => e.To));
  return view.nodes.filter((n) => n.Kind === 'start' || !led.has(n.ID)).map((n) => n.ID)
    .map((id) => [id, outline(view, [id]).length] as const).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([id]) => id);
}

/** The edges a run went along: into each step it reached, from the latest step that leads there. */
export function taken(view: View, run: Run | undefined): Set<string> {
  const out = new Set<string>();
  if (!run) return out;
  const kind = new Map(view.nodes.map((n) => [n.ID, n.Kind])), title = new Map(view.nodes.map((n) => [n.ID, n.Title]));
  const when = (id: string) => run.steps[id]?.at ?? '';
  const second = (id: string) => when(id).slice(0, 19); // a question's time is kept to the second
  const left = (e: GEdge) => run.steps[e.From]?.status === e.On;
  for (const id of Object.keys(run.steps)) {
    // A rule that only writes leaves no record, so a way through one is two edges.
    const ways = view.edges.filter((e) => e.To === id).flatMap((e) =>
      kind.get(e.From) === 'rule' ? view.edges.filter((x) => x.To === e.From && left(x)).map((x) => [x, e]) : left(e) ? [[e]] : []);
    const before = ways.filter(([e]) => second(e.From) <= second(id)).sort((a, b) => when(b[0].From).localeCompare(when(a[0].From)));
    if (before.length) before[0].forEach((e) => out.add(edgeID(e)));
    else view.edges.filter((e) => e.To === id && kind.get(e.From) === 'start' && title.get(e.From)!.startsWith('New record')).forEach((e) => out.add(edgeID(e)));
  }
  for (const e of view.edges) if (left(e) && kind.get(e.To) === 'end') out.add(edgeID(e));
  return out;
}

/** Two outcomes that lead to the same place are one line, which says so. */
export function joined(edges: GEdge[]): GEdge[] {
  const pair = (e: GEdge) => `${e.From}|${e.To}|${e.If}`;
  const good = new Set(edges.filter(isGood).map(pair));
  const bad = new Set(edges.filter((e) => !isGood(e)).map(pair));
  return edges.filter((e) => isGood(e) || !good.has(pair(e))).map((e) => (bad.has(pair(e)) && good.has(pair(e)) ? { ...e, Says: 'either way' } : e));
}

export const running = (s?: Step) => !!s && (s.status === 'running' || s.status === 'pending');

/** Where a run stands: the steps it waits on or, between two steps, the ones that can come next. */
export function stand(view: View, run?: Run): { at: string[]; state: 'waiting' | 'running' | 'between' | 'ended' } {
  if (!run) return { at: [], state: 'between' };
  const at = Object.keys(run.steps).filter((id) => running(run.steps[id]));
  if (at.length) return { at, state: at.some((id) => run.steps[id].status === 'pending') ? 'waiting' : 'running' };
  const last = Object.keys(run.steps).sort((a, b) => (run.steps[b].at ?? '').localeCompare(run.steps[a].at ?? ''))[0];
  const kind = new Map(view.nodes.map((n) => [n.ID, n.Kind]));
  const next = view.edges.filter((e) => e.From === last && e.On === run.steps[last].status).map((e) => e.To);
  const ended = next.length > 0 && next.every((id) => kind.get(id) === 'end');
  return { at: ended ? [] : next.filter((id) => kind.get(id) !== 'end'), state: ended ? 'ended' : 'between' };
}

/** Every node that can still be reached from some, those included. */
export function ahead(view: View, from: string[]): Set<string> {
  const seen = new Set(from), todo = [...from];
  while (todo.length) {
    const at = todo.pop()!;
    for (const e of view.edges) if (e.From === at && !seen.has(e.To)) { seen.add(e.To); todo.push(e.To); }
  }
  return seen;
}

export interface Line {
  n: number; node: GNode; depth: number;
  cond: string;                                    // what has to hold for this step to be taken
  then: { edge: GEdge; to: GNode; ref?: number }[]; // the ways off the main line
}

/** The main line from some nodes, as steps to read: what happens if every answer is yes. */
export function outline(view: View, from: string[]): Line[] {
  const byID = new Map(view.nodes.map((n) => [n.ID, n]));
  const out: Line[] = [], at = new Map<string, Line>();
  // Longest way first, so an optional step is listed ahead of the one it leads back to.
  const lens = new Map<string, number>();
  const len = (id: string): number => {
    if (!lens.has(id)) {
      lens.set(id, 0); // a way that comes back here adds nothing
      lens.set(id, 1 + Math.max(0, ...view.edges.filter((e) => e.From === id && isGood(e)).map((e) => len(e.To))));
    }
    return lens.get(id)!;
  };
  // stop holds the steps an optional way leads back to: they are listed after it, where it left off.
  const visit = (id: string, cond: string, depth: number, stop: string[]) => {
    const node = byID.get(id);
    if (!node || at.has(id) || stop.includes(id)) return;
    const line: Line = { n: out.length + 1, node, depth, cond, then: [] };
    if (node.Kind !== 'start') { out.push(line); at.set(id, line); }
    const ways = view.edges.filter((e) => e.From === id && byID.has(e.To));
    const good = ways.filter(isGood).sort((a, b) => len(b.To) - len(a.To));
    // A way that turns on something outside the record is a way off, not the main line.
    const main = good.filter((e) => !e.If || good.every((g) => g.If));
    line.then = [...ways.filter((e) => !isGood(e)), ...good.filter((e) => !main.includes(e))].map((edge) => ({ edge, to: byID.get(edge.To)! }));
    main.forEach((e, k) => {
      const rest = main.slice(k + 1).map((m) => m.To);
      visit(e.To, rest.length ? e.If : '', depth + (rest.length ? 1 : 0), [...stop, ...rest]);
    });
  };
  from.forEach((id) => visit(id, '', 0, []));
  for (const l of out) for (const t of l.then) t.ref = at.get(t.to.ID)?.n;
  return out;
}
