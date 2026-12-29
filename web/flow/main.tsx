import { Fragment, StrictMode, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import {
  Background, BackgroundVariant, BaseEdge, EdgeLabelRenderer, Handle, MarkerType, MiniMap, Panel, Position, ReactFlow,
  ReactFlowProvider, useReactFlow, type Edge, type EdgeProps, type Node, type NodeProps,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import './flow.css';
import { ahead, blanks, edgeID, isGood, joined, nodeName, outline, partOf, running, stand, startsOf, taken, type GEdge, type GNode, type Run, type Step, type View } from './graph';
import { W, arrange, type Route } from './layout';

const PATHS: Record<string, string> = {
  clock: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M12 7.5V12l3 2', start: 'M8 5.5v13l10.5-6.5z', rule: 'M13 3 5.5 13.5H12L11 21l7.5-10.5H12z',
  question: 'M4 5h16v11.5h-8L7.5 20v-3.5H4zM8.5 9h7M8.5 12.5h4.5', script: 'M3.5 5h17v14h-17zM7.5 9.5l2.5 2.5-2.5 2.5M12.5 15h4', agent: 'M12 3.5 14 10l6.5 2-6.5 2-2 6.5L10 14l-6.5-2L10 10z',
  person: 'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8M4.5 20.5c1-4 4-5.5 7.5-5.5s6.5 1.500 7.500 5.500', end: 'M6 21V4h11.500l-2.500 4 2.500 4H6',
  yes: 'M5 12.500l4.500 4.500L19 7.500', no: 'M6.500 6.500l11 11M17.500 6.500l-11 11', plus: 'M12 5v14M5 12h14', minus: 'M5 12h14', fit: 'M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5',
  here: 'M12 8.500a3.500 3.500 0 1 0 0 7 3.500 3.500 0 0 0 0-7M12 2.500v3M12 18.500v3M2.500 12h3M18.500 12h3', back: 'M14.500 5.500 8 12l6.500 6.500', copy: 'M8.500 8.500h11v11h-11zM5 15.500V4.500h11',
};
const Icon = ({ of }: { of: string }) => <svg className="icon" viewBox="0 0 24 24" aria-hidden="true"><path d={PATHS[of]} /></svg>;
const iconOf = (n: GNode) => (n.Kind === 'task' ? (n.Runs in PATHS ? n.Runs : 'script') : n.Kind === 'start' && n.Title.startsWith('Every') ? 'clock' : n.Kind);

const KIND: Record<string, string> = { start: 'Starts', rule: 'Automatic', question: 'Asks a person', end: 'Ends' };
const kindOf = (n: GNode) => (n.Kind === 'task' ? { agent: 'Agent', person: 'Task for a person' }[n.Runs] ?? 'Script' : KIND[n.Kind]);
const SAY: Record<string, string> = { pending: 'Waiting', running: 'Running', done: 'Done', failed: 'Failed', cancelled: 'Cancelled', yes: 'Yes', no: 'No', orphaned: 'Withdrawn' };
const ON: Record<string, string> = { yes: 'yes', no: 'no', done: '', failed: 'fails', cancelled: 'cancelled' };
const tone = (s?: Step) => (!s ? '' : s.status === 'done' || s.status === 'yes' ? 'good' : s.status === 'failed' || s.status === 'no' ? 'bad' : s.status === 'pending' ? 'wait' : s.status === 'running' ? 'run' : 'off');
const RANK = { faded: 0, side: 1, main: 2, taken: 3, lit: 4 };
/** As tall as its words need, up to three lines. */
const tall = (n: GNode) => {
  let line = 1, x = 0;
  for (const w of nodeName(n).split(' ')) { const l = w.length + (w.includes('‹') ? 1 : 0); if (x && x + l > 30) { line++; x = 0; } x += l + 1; }
  return 44 + 20.25 * Math.min(line, 3);
};
/** Where the arrows meet a card, said rather than measured, so they are drawn with it. */
const ends = (n: GNode) => [{ type: 'target' as const, position: Position.Top, x: W / 2, y: 0, width: 1, height: 1 }, { type: 'source' as const, position: Position.Bottom, x: W / 2, y: tall(n), width: 1, height: 1 }];
const clock = (at?: string) => (at ? new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '');
const span = (from?: string, to?: string | number) => {
  if (!from || !to) return '';
  const s = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000));
  return s < 1 ? 'under 1 s' : s < 60 ? `${s} s` : s < 3600 ? `${Math.round(s / 60)} min` : s < 86400 ? `${Math.floor(s / 3600)} h ${Math.round((s % 3600) / 60)} min` : `${Math.round(s / 86400)} days`;
};
const named = (charter: string) => charter || 'the charter with no address';
const who = (by?: string) => (by ?? '').replace(/^user:/, '');
/** A condition on another record is named by that record's last segment. */
const short = (s: string) => s.replace(/(?:[\w-]+\.){2,}([\w-]+): /g, '$1 ');
/** A condition where there is little room: one that takes reading is left to the step's details. */
const when = (s: string) => { const t = short(s); return /[!{[\\]/.test(t) || t.length > 60 ? 'on a condition' : `if ${t}`; };
const cap = (s: string) => s[0].toUpperCase() + s.slice(1);
const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
const calm = () => matchMedia('(prefers-reduced-motion: reduce)').matches;

/** Text in which what is not known yet stands as a blank, and a long commit is cut to what people read. */
function Rich({ text }: { text: string }): ReactNode {
  return text.split(/(‹[^›]*›|\b[0-9a-f]{40}\b|\bv\d[\w.-]*\w)/).map((p, i) => (/^v\d/.test(p) ? <span key={i} className="one">{p}</span> : p.startsWith('‹') ? <i key={i} className="blank">{p.slice(1, -1)}</i> : /^[0-9a-f]{40}$/.test(p) ? <code key={i} title={p}>{p.slice(0, 9)}</code> : <Fragment key={i}>{p}</Fragment>));
}

/** The list in a question, as a list. */
function Pose({ text }: { text: string }) {
  const m = text.match(/^([\s\S]*?)(\[(?:"(?:[^"\\]|\\.)*",?\s*)+\])([\s\S]*)$/);
  let items: string[] = [];
  if (m) try { items = JSON.parse(m[2]); } catch { /* it stays as it was written */ }
  if (!m || !items.length) return <p className="pose"><Rich text={text} /></p>;
  return <><p className="pose"><Rich text={m[1].trim()} /></p><ul className="pose">{items.map((x) => <li key={x}>{x}</li>)}</ul>{m[3].trim() && <p className="pose"><Rich text={m[3].trim()} /></p>}</>;
}

type Card = Node<{ n: GNode; no?: number; other: boolean; step?: Step; faded: boolean; chosen: boolean }, 'card'>;
type Wire = Edge<{ e: GEdge; state: keyof typeof RANK; route: Route }, 'wire'>;

function CardNode({ data: { n, no, other, step, faded, chosen } }: NodeProps<Card>) {
  return (
    <div className={`card k-${n.Kind} t-${tone(step)} ${faded ? 'faded' : ''} ${chosen ? 'chosen' : ''}`} style={{ height: tall(n) }}>
      <Handle type="target" position={Position.Top} />
      <span className="tile"><Icon of={iconOf(n)} /></span>
      <div className="card-b">
        <div className="card-k">{no && <b>{no}</b>}<span>{kindOf(n)}{other && `, in ${named(n.Charter)}`}</span>{step && <span className="chip"><Status step={step} />{SAY[step.status] ?? step.status}</span>}</div>
        <div className="card-t"><Rich text={nodeName(n, step)} /></div>
      </div>
      <Handle type="source" position={Position.Bottom} />
    </div>
  );
}

const Status = ({ step }: { step: Step }) => {
  const t = tone(step);
  return t === 'good' ? <Icon of="yes" /> : t === 'bad' ? <Icon of="no" /> : t === 'run' ? <i className="spin" /> : t === 'wait' ? <i className="beat" /> : null;
};

function WireEdge({ data, markerEnd }: EdgeProps<Wire>) {
  const { e, state, route } = data!;
  const words = [e.Says === 'either way' ? e.Says : ON[e.On] ?? e.On, e.If && when(e.If)].filter(Boolean).join(', ');
  return (
    <>
      <BaseEdge path={route.d} markerEnd={markerEnd} className={`wire w-${state} ${isGood(e) ? '' : 'w-bad'}`} />
      {words && state !== 'faded' && <EdgeLabelRenderer><div className={`pill w-${state} ${isGood(e) ? '' : 'w-bad'}`} style={{ transform: `translate(-50%,-50%) translate(${route.x}px,${route.y}px)` }}>{words}</div></EdgeLabelRenderer>}
    </>
  );
}
const nodeTypes = { card: CardNode }, edgeTypes = { wire: WireEdge };

function App() {
  const [view, setView] = useState<View>();
  const [error, setError] = useState('');
  const [heard, setHeard] = useState(0);
  const [charter, setCharter] = useState<string>();   // undefined follows the run
  const [subject, setSubject] = useState<string>();   // undefined follows the newest run; '' is the plan
  const [sides, setSides] = useState(true);
  const [picked, setPicked] = useState<string>();
  const canvas = useRef<HTMLDivElement>(null);
  const flow = useReactFlow();

  const wanted = subject ?? view?.runs[0]?.subject ?? '';
  useEffect(() => {
    let stop = false, t: ReturnType<typeof setTimeout>;
    const load = async () => {
      try {
        const r = await fetch(`/view?run=${encodeURIComponent(wanted)}`);
        if (!r.ok) throw new Error((await r.text()).trim());
        const v: View = await r.json();
        if (!stop) { setView((old) => (JSON.stringify(old) === JSON.stringify(v) ? old : v)); setError(''); setHeard(Date.now()); }
      } catch (e) { if (!stop) setError(e instanceof Error ? e.message : String(e)); }
      if (!stop) t = setTimeout(load, 2000);
    };
    load();
    return () => { stop = true; clearTimeout(t); };
  }, [wanted]);
  useEffect(() => {
    const esc = (e: KeyboardEvent) => { if (e.key === 'Escape') { setPicked(undefined); } };
    addEventListener('keydown', esc);
    return () => removeEventListener('keydown', esc);
  }, []);

  const charters = useMemo(() => [...new Set(view?.nodes.map((n) => n.Charter))].sort(), [view]);
  const run0 = view?.runs.find((r) => r.subject === wanted);
  const ofRun = run0 && view?.nodes.find((n) => n.ID in run0.steps)?.Charter;
  const count = (c: string) => view!.nodes.filter((n) => n.Charter === c).length;
  const shown = charter ?? ofRun ?? [...charters].sort((a, b) => count(b) - count(a))[0] ?? '';
  const part = useMemo(() => view && partOf(view, shown), [view, shown]);
  const run = part?.runs.find((r) => r.subject === wanted);
  const starts = useMemo(() => (part ? startsOf(part) : []), [part]);
  const plan = useMemo(() => (part ? outline(part, starts) : []), [part, starts]);
  const number = useMemo(() => new Map(plan.filter((l) => l.node.Kind !== 'end').map((l, i) => [l.node.ID, i + 1])), [plan]);

  const here = part && run ? stand(part, run).at : [];
  const reach = useMemo(() => (part ? ahead(part, run ? here : starts) : new Set<string>()), [part, here.join(), run?.subject, starts]);
  const took = useMemo(() => (part ? taken(part, run) : new Set<string>()), [part, run]);
  const been = useMemo(() => {
    const s = new Set(Object.keys(run?.steps ?? {}));
    part?.edges.forEach((e) => { if (took.has(edgeID(e))) { s.add(e.From); s.add(e.To); } });
    return s;
  }, [part, run, took]);

  // What is drawn: all of it, or the main line and whatever this run went through.
  const drawn = useMemo<View | undefined>(() => {
    if (!part || sides) return part;
    const good = part.edges.filter((e) => (isGood(e) && !(e.If && part.edges.some((x) => x.From === e.From && isGood(x) && !x.If))) || took.has(edgeID(e)));
    const ids = new Set([...ahead({ ...part, edges: good }, starts), ...been]);
    return { ...part, nodes: part.nodes.filter((n) => ids.has(n.ID)), edges: good.filter((e) => ids.has(e.From) && ids.has(e.To)) };
  }, [part, sides, been, took, starts]);
  const shape = drawn && JSON.stringify([drawn.nodes.map((n) => n.ID), drawn.edges.map(edgeID)]);
  const lines = useMemo(() => joined(drawn?.edges ?? []), [drawn]);
  const map = useMemo(() => (drawn ? arrange(drawn, lines, tall) : undefined), [shape]);

  const nodes: Card[] = (drawn?.nodes ?? []).map((n) => ({
    id: n.ID, type: 'card', position: map!.at.get(n.ID)!, width: W, height: tall(n), handles: ends(n), ariaLabel: `${kindOf(n)}: ${nodeName(n, run?.steps[n.ID])}`,
    data: { n, no: number.get(n.ID), other: n.Charter !== shown, step: run?.steps[n.ID], chosen: picked === n.ID, faded: !reach.has(n.ID) && !been.has(n.ID) },
  }));
  const edges: Wire[] = lines.filter((e) => map!.routes.has(edgeID(e))).map((e) => {
    const went = took.has(edgeID(e)) || (e.Says === 'either way' && drawn!.edges.some((x) => x.From === e.From && x.To === e.To && took.has(edgeID(x))));
    const state: keyof typeof RANK = picked === e.From ? 'lit' : went ? 'taken' : !reach.has(e.From) ? 'faded' : isGood(e) ? 'main' : 'side';
    return { id: edgeID(e), source: e.From, target: e.To, type: 'wire' as const, data: { e, state, route: map!.routes.get(edgeID(e))! }, markerEnd: { type: MarkerType.ArrowClosed, width: 15, height: 15, color: `var(--${!isGood(e) && (state === 'lit' || state === 'taken') ? 'bad' : `w-${state}`})` } };
  }).sort((a, b) => RANK[a.data!.state] - RANK[b.data!.state]);

  /** At a size to read: the top of the plan, or where the run is. */
  const frame = useCallback((id?: string, quick = false) => {
    const box = canvas.current?.getBoundingClientRect();
    if (!box || !map) return;
    const zoom = Math.max(0.55, Math.min(1, (box.width - 88) / map.width)), at = id && map.at.get(id);
    const edge = 72; // clear of the buttons
    const fits = map.width * zoom <= box.width - 87;
    const x = fits ? Math.max(edge, (box.width - map.width * zoom) / 2) : at ? Math.min(edge, box.width / 2 - (at.x + W / 2) * zoom) : edge;
    flow.setViewport({ x, y: at ? Math.min(28, box.height * 0.38 - at.y * zoom) : 28, zoom }, { duration: calm() || quick ? 0 : 450 });
  }, [map, flow]);
  const all = useCallback(() => {
    const box = canvas.current!.getBoundingClientRect(), zoom = Math.min(1, (box.width - 48) / map!.width, (box.height - 40) / map!.height);
    flow.setViewport({ x: (box.width - map!.width * zoom) / 2, y: (box.height - map!.height * zoom) / 2, zoom }, { duration: calm() ? 0 : 400 });
  }, [map, flow]);
  const focus = here[0] ?? '', state = part && run && stand(part, run).state;
  const opened = useRef(false);
  useEffect(() => {
    if (state === 'between' && opened.current) return; // the next step is a moment away: stay
    const t = setTimeout(() => { if (state === 'ended' && opened.current) all(); else frame(focus || undefined, !opened.current); opened.current = true; }, 50);
    return () => clearTimeout(t);
  }, [frame, all, focus, state, wanted]);
  const go = useCallback((id: string) => { setPicked(id); frame(id); }, [frame]);

  if (!view) return <Blank error={error} />;
  const node = part?.nodes.find((n) => n.ID === picked);
  return (
    <div className="app">
      <header>
        <b className="mark">viff</b>
        <Pick label="Charter" value={shown} set={(v) => { setCharter(v); setSubject(''); setPicked(undefined); }} of={charters.map((c) => [c, named(c)])} />
        {view.live && <Pick label="Show" value={run ? wanted : ''} set={(v) => { setSubject(v); setPicked(undefined); }}
          of={[['', 'The plan'], ...part!.runs.map((r): [string, string] => [r.subject, `${r.subject.split('.').pop()}, ${{ ended: 'ended', waiting: 'waiting', running: 'running', between: 'moving on' }[stand(part!, r).state]}`])]} />}
        <label className="switch"><input type="checkbox" checked={sides} onChange={(e) => setSides(e.target.checked)} /><i />No and failure paths</label>
        <span className={`from ${error ? 'bad' : view.live ? 'live' : ''}`}>{error ? 'Not connected' : view.live ? 'Live' : 'From a file'}<small>{view.from}</small></span>
      </header>
      {error && <div className="lost" role="status"><b>{lost(error) ? `viff at ${view.from} is not answering.` : 'viff answered with an error.'}</b> This is how things stood at {clock(new Date(heard).toISOString())}. The page tries again every 2 seconds.<details><summary>What went wrong</summary>{error}</details></div>}
      <main>
        <div className="canvas" ref={canvas}>
          <ReactFlow nodes={nodes} edges={edges} nodeTypes={nodeTypes} edgeTypes={edgeTypes} nodesDraggable={false} nodesConnectable={false} edgesFocusable={false} panOnScroll
            onNodeClick={(_, n) => setPicked(n.id === picked ? undefined : n.id)} onPaneClick={() => setPicked(undefined)} minZoom={0.05} maxZoom={1.6} attributionPosition="bottom-left">
            <Background variant={BackgroundVariant.Dots} gap={24} size={1.2} color="var(--dots)" />
            <MiniMap position="bottom-right" pannable zoomable nodeBorderRadius={14} nodeColor={(n) => `var(--m-${tone((n as Card).data.step) || ((n as Card).data.n.Kind === 'question' ? 'ask' : 'plain')})`} maskColor="var(--mask)" style={{ width: 120, height: 210 }} />
            <Panel position="top-left" className="tools">
              <button title="Zoom in" aria-label="Zoom in" onClick={() => flow.zoomIn({ duration: 150 })}><Icon of="plus" /></button>
              <button title="Zoom out" aria-label="Zoom out" onClick={() => flow.zoomOut({ duration: 150 })}><Icon of="minus" /></button>
              <button title="Show all of it" aria-label="Show all of it" onClick={all}><Icon of="fit" /></button>
              <button title={focus ? 'Go to the current step' : 'Go to the top'} aria-label={focus ? 'Go to the current step' : 'Go to the top'} onClick={() => frame(focus || undefined)}><Icon of="here" /></button>
            </Panel>
          </ReactFlow>
        </div>
        <aside key={picked ?? ''}>{node ? <Detail node={node} no={number.get(node.ID)} step={run?.steps[node.ID]} view={part!} back={() => setPicked(undefined)} go={go} />
          : <Next view={part!} run={run} from={run ? here : starts} number={number} go={go} still={!!error} />}</aside>
      </main>
    </div>
  );
}

const lost = (e: string) => /refused|timeout|no such host|Failed to fetch|NetworkError|Load failed|EOF|reset/i.test(e);

function Blank({ error }: { error: string }) {
  return <div className="blank-page"><b className="mark">viff</b><h1>{!error ? 'Reading the charters…' : lost(error) ? 'viff is not answering' : 'The charters could not be read'}</h1>
    {error && <><p>The page tries again every 2 seconds, and opens as soon as it can.</p><pre>{error}</pre></>}</div>;
}

const Pick = ({ label, value, set, of }: { label: string; value: string; set: (v: string) => void; of: [string, string][] }) => (
  <label className="pick"><span>{label}</span><select value={value} onChange={(e) => set(e.target.value)}>{of.map(([v, t]) => <option key={v} value={v}>{t}</option>)}</select></label>
);

function Copy({ text, children }: { text: string; children: ReactNode }) {
  const [did, setDid] = useState(false);
  return <button className="copy" onClick={() => navigator.clipboard.writeText(text).then(() => { setDid(true); setTimeout(() => setDid(false), 1600); })}><Icon of={did ? 'yes' : 'copy'} />{did ? 'Copied' : children}</button>;
}

/** The page only reads, so an answer is a command to paste. */
function Answer({ step }: { step: Step }) {
  return <div className="answer"><p>To answer, copy a command and run it in a terminal.</p>{step.answers!.map(({ option: a, command }) => <div key={a}><Copy text={command}>{a === 'proceed' ? 'Copy yes' : a === 'deny' ? 'Copy no' : `Copy “${a}”`}</Copy><code>{command}</code></div>)}</div>;
}

function Next({ view, run, from, number, go, still }: { view: View; run?: Run; from: string[]; number: Map<string, number>; go: (id: string) => void; still: boolean }) {
  const { state } = stand(view, run);
  const lines = outline(view, from).filter((l) => !run || !from.includes(l.node.ID) || !running(run.steps[l.node.ID]));
  const steps = Object.entries(run?.steps ?? {}).map(([id, s]) => ({ s, n: view.nodes.find((n) => n.ID === id)! })).filter((x) => x.n).sort((a, b) => (a.s.at ?? '').localeCompare(b.s.at ?? ''));
  const past = steps.filter((x) => !running(x.s)), nowOn = steps.filter((x) => running(x.s));
  const todo = lines.filter((l) => l.node.Kind !== 'end'), asks = todo.filter((l) => l.node.Kind === 'question').length;
  const fact = (k: string) => run?.facts?.find(([x]) => x === k)?.[1];
  const title = !run ? 'What will happen' : state === 'ended' ? fact('outcome') || 'This run has ended' : state === 'waiting' ? 'Waiting for an answer' : state === 'running' ? nodeName(nowOn[0].n) : 'Moving to the next step';
  const facts = (run?.facts ?? []).filter(([k]) => k !== 'outcome');
  return (
    <>
      <div className="top">
        {run && <span className={`state st-${still ? 'off' : state}`}>{{ ended: 'Ended', waiting: 'Needs a person', running: 'Running', between: 'Running' }[state]}</span>}
        <h1>{title[0].toUpperCase() + title.slice(1)}</h1>
        <p>{!run ? `${plural(todo.length, 'step')} when every answer is yes. ${asks ? `${plural(asks, 'time')} it stops and asks a person.` : 'It never stops to ask a person.'}`
          : state === 'ended' ? `${plural(past.length, 'step')} in ${span(steps[0]?.s.at, steps[steps.length - 1]?.s.end ?? steps[steps.length - 1]?.s.at)}.`
          : `${plural(past.length, 'step')} so far, ${todo.length ? `up to ${todo.length} to go` : 'this is the last'}${asks ? `, ${asks} of them ${asks === 1 ? 'a question' : 'questions'}` : ''}.`}</p>
        <div className="bar" aria-hidden="true">{past.map((x) => <i key={x.n.ID} className={`t-${tone(x.s)}`} />)}{nowOn.map((x) => <i key={x.n.ID} className={`t-${tone(x.s)}`} />)}{todo.map((l) => <i key={l.node.ID} className={l.node.Kind === 'question' ? 'ask' : ''} />)}</div>
      </div>
      {past.length > 0 && <><h2>{state === 'ended' ? 'What happened' : 'Done so far'}</h2><ol className="line past">{past.map(({ n, s }) => (
        <li key={n.ID} className={`t-${tone(s)}`}><span className="dot"><Status step={s} /></span><button onClick={() => go(n.ID)}><b><Rich text={nodeName(n, s)} /></b>
          <small>{clock(s.at)}{n.Kind === 'question' ? `, ${s.status === 'orphaned' ? 'withdrawn before anyone answered' : `${SAY[s.status] ?? s.status}${s.by ? ` from ${who(s.by)}` : ''}`}` : `${s.status === 'done' ? '' : `, ${SAY[s.status]?.toLowerCase()}`}${s.end ? `, took ${span(s.at, s.end)}` : ''}`}</small>{s.err && <span className="why">{s.err}</span>}</button></li>))}</ol></>}
      {nowOn.map(({ n, s }) => (
        <section key={n.ID} className={`now t-${tone(s)}`}>
          <button onClick={() => go(n.ID)}><small><Status step={s} />{n.Kind === 'question' ? `Asked ${span(s.at, Date.now())} ago` : `Running for ${span(s.at, Date.now())}`}</small><b><Rich text={nodeName(n, s)} /></b></button>
          {n.Kind === 'question' && <Pose text={(s.pose ?? '').slice(nodeName(n, s).length).trim()} />}
          {s.answers && !still && <Answer step={s} />}
        </section>))}
      {lines.length > 0 && <><h2>{run ? 'Then, if every answer is yes' : 'Step by step'}</h2>
        <ol className="line">{lines.map((l) => (
          <li key={l.node.ID} className={`k-${l.node.Kind} ${l.depth ? 'deeper' : ''}`}>
            <span className="dot">{number.get(l.node.ID) ?? <Icon of={iconOf(l.node)} />}</span>
            {l.cond && <em>Only {when(l.cond)}</em>}
            <button onClick={() => go(l.node.ID)}><b><Rich text={nodeName(l.node)} /></b>
              {l.node.Pose && <span className="more"><Rich text={blanks(l.node.Pose).slice(nodeName(l.node).length).trim()} /></span>}</button>
            {l.then.map((t) => <small key={edgeID(t.edge)} className={isGood(t.edge) ? '' : 'else'}>{t.edge.If ? cap(when(t.edge.If)) : t.edge.On === 'no' ? 'If no' : t.edge.On === 'failed' ? 'If it fails' : `If ${t.edge.On}`}: {number.has(t.to.ID) ? `go to ${number.get(t.to.ID)}, ${nodeName(t.to)}` : <Rich text={nodeName(t.to)} />}</small>)}
          </li>))}</ol></>}
      {facts.length > 0 && <><h2>On the record</h2><dl className="facts">{facts.map(([k, v]) => <div key={k}><dt>{k}</dt><dd><Rich text={v} /></dd></div>)}</dl></>}
    </>
  );
}

function Detail({ node: n, no, step, view, back, go }: { node: GNode; no?: number; step?: Step; view: View; back: () => void; go: (id: string) => void }) {
  const out = view.edges.filter((e) => e.From === n.ID), into = view.edges.filter((e) => e.To === n.ID);
  const name = (id: string) => nodeName(view.nodes.find((x) => x.ID === id)!);
  const Way = ({ e, id }: { e: GEdge; id: string }) => {
    const says = e.Says || e.Writes;
    return <li><button onClick={() => go(id)}><span className={`way ${isGood(e) ? '' : 'w-bad'}`}>{{ yes: 'Yes', no: 'No', done: 'Done', failed: 'Fails' }[e.On] ?? (e.On || 'Next')}</span>
      <span><b><Rich text={name(id)} /></b>{e.If && <small className={when(e.If) === 'on a condition' ? 'raw' : ''}>If {short(e.If)}</small>}{id === e.To && says && says !== name(id) && <small>{says}</small>}</span></button></li>;
  };
  return (
    <>
      <button className="back" onClick={back}><Icon of="back" />All steps</button>
      <div className="top">
        <span className={`kind k-${n.Kind}`}><Icon of={iconOf(n)} />{kindOf(n)}{no && `, step ${no}`}</span>
        <h1><Rich text={nodeName(n, step)} /></h1>
        {n.About && n.About !== `${n.Title}.` && <p>{n.About}</p>}
      </div>
      {step && <section className={`now t-${tone(step)}`}><small><Status step={step} />{SAY[step.status] ?? step.status}{step.by && ` from ${who(step.by)}`}, {clock(step.at)}{step.end && n.Kind !== 'question' && `, took ${span(step.at, step.end)}`}</small>{step.err && <pre>{step.err}</pre>}{step.answers && <Answer step={step} />}</section>}
      {n.Pose && <><h2>The whole question</h2><Pose text={step?.pose || blanks(n.Pose)} /><h2>Who may answer</h2><p>{n.Who?.length ? n.Who.map(who).join(', ') : 'Anyone who can answer questions on this viff.'}</p></>}
      {out.length > 0 && <><h2>What comes next</h2><ul className="ways">{out.map((e) => <Way key={edgeID(e)} e={e} id={e.To} />)}</ul></>}
      {into.length > 0 && <><h2>What leads here</h2><ul className="ways">{into.map((e) => <Way key={edgeID(e)} e={e} id={e.From} />)}</ul></>}
      {n.When && <><h2>When this rule acts</h2><p><code>{n.Subject}</code>: {n.When}</p></>}
      {n.Body && <><div className="h2"><h2>{n.Runs === 'script' ? 'The script' : 'The prompt'}</h2><Copy text={n.Body.trim()}>Copy</Copy></div>
        <pre>{n.Body.trim().split('\n').map((l, i) => <Fragment key={i}>{/^\s*#/.test(l) ? <span className="rem">{l}</span> : l}{'\n'}</Fragment>)}</pre></>}
    </>
  );
}

createRoot(document.getElementById('root')!).render(<StrictMode><ReactFlowProvider><App /></ReactFlowProvider></StrictMode>);
