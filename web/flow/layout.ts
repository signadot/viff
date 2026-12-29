// Where each step and each line goes: the main line straight down the first column, what is optional or
// goes wrong beside it, and every long way to another step on a track down the right side.
import { edgeID, isGood, outline, startsOf, type GEdge, type GNode, type View } from './graph';

export const W = 312, COL = 64, GAP = 58;
export interface Route { d: string; x: number; y: number }
export interface Placed { at: Map<string, { x: number; y: number }>; routes: Map<string, Route>; width: number; height: number }
type Cell = { row: number; col: number };
type Pt = [number, number];

/** A line through points, its corners rounded. */
function round(pts: Pt[]): string {
  const p = pts.filter((a, i) => !i || a[0] !== pts[i - 1][0] || a[1] !== pts[i - 1][1]);
  let d = `M${p[0]}`;
  for (let i = 1; i < p.length - 1; i++) {
    const [a, b, c] = [p[i - 1], p[i], p[i + 1]];
    const to = (q: Pt): Pt => {
      const len = Math.hypot(q[0] - b[0], q[1] - b[1]), r = Math.min(14, len / 2);
      return [b[0] + ((q[0] - b[0]) / len) * r, b[1] + ((q[1] - b[1]) / len) * r];
    };
    d += `L${to(a)}Q${b} ${to(c)}`;
  }
  return `${d}L${p[p.length - 1]}`;
}

/** The nodes that hang together, each group apart. */
function groups(view: View): GNode[][] {
  const near = new Map(view.nodes.map((n) => [n.ID, [] as string[]]));
  for (const e of view.edges) { near.get(e.From)?.push(e.To); near.get(e.To)?.push(e.From); }
  const seen = new Set<string>(), out: GNode[][] = [];
  for (const n of view.nodes) {
    if (seen.has(n.ID)) continue;
    const ids = new Set([n.ID]);
    for (const id of ids) for (const x of near.get(id) ?? []) ids.add(x);
    ids.forEach((id) => seen.add(id));
    out.push(view.nodes.filter((x) => ids.has(x.ID)));
  }
  return out.sort((a, b) => b.length - a.length);
}

export function arrange(view: View, lines: GEdge[], tall: (n: GNode) => number): Placed {
  const all: Placed = { at: new Map(), routes: new Map(), width: 0, height: 0 };
  for (const nodes of groups(view)) {
    const ids = new Set(nodes.map((n) => n.ID));
    one(nodes, view.edges.filter((e) => ids.has(e.From)), lines.filter((e) => ids.has(e.From)), view, tall, all);
  }
  return all;
}

function one(nodes: GNode[], edges: GEdge[], lines: GEdge[], view: View, tall: (n: GNode) => number, all: Placed) {
  const left = all.width ? all.width + 120 : 0;
  const starts = startsOf({ ...view, nodes, edges }).map((id) => nodes.find((n) => n.ID === id)!);
  const roots = starts.length ? starts : nodes.filter((n) => !edges.some((e) => e.To === n.ID));
  const spine = outline({ ...view, nodes, edges }, (roots.length ? roots : nodes.slice(0, 1)).map((n) => n.ID)).filter((l) => l.node.Kind !== 'start');
  const onSpine = new Map(spine.map((l) => [l.node.ID, l]));
  const sole = (n: GNode) => n.Kind === 'end' && !onSpine.has(n.ID) && new Set(edges.filter((e) => e.To === n.ID).map((e) => e.From)).size === 1;

  // Rows: each step below all that lead to it. An edge that would close a loop orders nothing.
  const after = new Map(nodes.map((n) => [n.ID, new Set<string>()]));
  const leads = (a: string, b: string): boolean => a === b || [...after.get(a)!].some((x) => leads(x, b));
  const order = (a: string, b: string) => { if (!leads(b, a)) after.get(a)!.add(b); };
  spine.slice(1).forEach((l, i) => order(spine[i].node.ID, l.node.ID));
  const inner = nodes.filter((n) => n.Kind !== 'start' && !sole(n)), isIn = new Set(inner.map((n) => n.ID));
  [...edges].sort((a, b) => +isGood(b) - +isGood(a)).forEach((e) => { if (isIn.has(e.From) && isIn.has(e.To)) order(e.From, e.To); });
  const row = new Map<string, number>();
  const depth = (id: string): number => {
    if (!row.has(id)) row.set(id, 1 + Math.max(0, ...inner.filter((n) => after.get(n.ID)!.has(id)).map((n) => depth(n.ID))));
    return row.get(id)!;
  };
  inner.forEach((n) => depth(n.ID));

  const cell = new Map<string, Cell>(), full = new Set<string>();
  const put = (id: string, r: number, from: number) => {
    let c = from;
    while (full.has(`${r},${c}`)) c++;
    full.add(`${r},${c}`); cell.set(id, { row: r, col: c });
  };
  spine.forEach((l) => put(l.node.ID, row.get(l.node.ID)!, Math.min(l.depth, 2)));
  inner.filter((n) => !onSpine.has(n.ID)).sort((a, b) => row.get(a.ID)! - row.get(b.ID)!).forEach((n) => put(n.ID, row.get(n.ID)!, 1));
  roots.filter((n) => n.Kind === 'start').forEach((n) => {
    const to = edges.filter((e) => e.From === n.ID).map((e) => cell.get(e.To)).filter((c): c is Cell => !!c).sort((a, b) => a.row - b.row)[0];
    put(n.ID, to ? to.row - 1 : 0, to?.col ?? 0);
  });
  nodes.filter(sole).forEach((n) => { const from = cell.get(edges.find((e) => e.To === n.ID)!.From); if (from) put(n.ID, from.row, from.col + 1); });
  nodes.forEach((n) => { if (!cell.has(n.ID)) put(n.ID, 0, 1); });

  const rows = Math.max(...[...cell.values()].map((c) => c.row)) + 1, cols = Math.max(...[...cell.values()].map((c) => c.col)) + 1;
  const byID = new Map(nodes.map((n) => [n.ID, n]));
  const high = Array.from({ length: rows }, (_, r) => Math.max(0, ...[...cell].filter(([, c]) => c.row === r).map(([id]) => tall(byID.get(id)!))));
  const top: number[] = [];
  high.reduce((y, h, r) => { top[r] = y; return h ? y + h + GAP : y; }, 0);
  const x = (c: number) => left + c * (W + COL), right = x(cols - 1) + W;
  // In its row a card sits at the top, so a line down to the next row starts at the card's own foot.
  for (const [id, c] of cell) all.at.set(id, { x: x(c.col), y: top[c.row] });

  const empty = (c: number, a: number, b: number) => { for (let r = a + 1; r < b; r++) if (full.has(`${r},${c}`)) return false; return true; };
  const open = (c: Cell) => { for (let k = c.col + 1; k < cols; k++) if (full.has(`${c.row},${k}`)) return false; return true; };
  const tracks: string[] = [];
  for (const e of lines) {
    const s = cell.get(e.From), t = cell.get(e.To);
    if (!s || !t) continue;
    const sh = tall(byID.get(e.From)!), th = tall(byID.get(e.To)!);
    const sx = x(s.col) + W / 2, sb = top[s.row] + sh, tx = x(t.col) + W / 2, tt = top[t.row];
    const below = top[s.row] + high[s.row] + GAP / 2, above = tt - GAP / 2, far = !isGood(e) && t.row - s.row > 1;
    const set = (pts: Pt[], lx: number, ly: number) => all.routes.set(edgeID(e), { d: round(pts), x: lx, y: ly });
    if (t.row === s.row && t.col === s.col + 1) { const y = top[s.row] + Math.min(sh, th) / 2; set([[x(s.col) + W, y], [x(t.col), y]], x(t.col) - COL / 2 - 4, y); continue; }
    if (t.row > s.row && !far) {
      if (s.col === t.col && empty(s.col, s.row, t.row)) { set([[sx, sb], [tx, tt]], sx, t.row - s.row > 1 ? (sb + tt) / 2 : (sb + tt) / 2); continue; }
      if (s.col !== t.col && empty(t.col, s.row, t.row)) { set([[sx, sb], [sx, below], [tx, below], [tx, tt]], (sx + tx) / 2, below); continue; }
      if (s.col !== t.col && empty(s.col, s.row, t.row)) { set([[sx, sb], [sx, above], [tx, above], [tx, tt]], (sx + tx) / 2, above); continue; }
    }
    if (!tracks.includes(e.To)) tracks.push(e.To);
    const track = right + 56 + tracks.indexOf(e.To) * 20, out = open(s), into = open(t);
    const sy = top[s.row] + sh / 2, ty = tt + th / 2;
    set([...(out ? [[x(s.col) + W, sy]] : [[sx, sb], [sx, below]]) as Pt[], [track, out ? sy : below], [track, into ? ty : above], ...(into ? [[x(t.col) + W, ty]] : [[tx, above], [tx, tt]]) as Pt[]],
      out ? x(s.col) + W + 34 : sx + 60, out ? sy : below);
  }
  all.width = right + (tracks.length ? 56 + tracks.length * 20 : 0);
  all.height = Math.max(all.height, top[rows - 1] + high[rows - 1]);
}
