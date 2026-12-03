import {
  ReactFlow,
  Background,
  BackgroundVariant,
  Handle,
  Position,
  MarkerType,
  type Node,
  type Edge,
  type NodeProps,
  type NodeTypes,
} from '@xyflow/react';
import type { CSSProperties } from 'react';
import '@xyflow/react/dist/style.css';
import './architecture.css';

const COLOR = {
  brand: '#6FB8E0',
  auto: '#3BD79A',
  ask: '#FFC24B',
  park: '#94A2C6',
  line: '#2a3a49',
} as const;

interface NodeData extends Record<string, unknown> {
  variant: 'sys' | 'core' | 'stage';
  title?: string;
  sub?: string;
  kicker?: string;
  accent?: string;
  lines?: string[];
  gate?: boolean;
}
type FlowNode = Node<NodeData, 'v'>;

function Handles() {
  return (
    <>
      <Handle id="tl" type="target" position={Position.Left} className="vh" />
      <Handle id="sr" type="source" position={Position.Right} className="vh" />
      <Handle id="st" type="source" position={Position.Top} className="vh" />
      <Handle id="tt" type="target" position={Position.Top} className="vh" />
      <Handle id="sb" type="source" position={Position.Bottom} className="vh" />
      <Handle id="tb" type="target" position={Position.Bottom} className="vh" />
    </>
  );
}

function VNode(props: NodeProps) {
  const data = props.data as NodeData;
  const accent = data.accent ?? COLOR.brand;

  if (data.variant === 'sys') {
    return (
      <div className="vn vn-sys" style={{ '--acc': accent } as CSSProperties}>
        <Handles />
        <span className="vn-dot" />
        <div className="vn-txt">
          <b>{data.title}</b>
          <small>{data.sub}</small>
        </div>
      </div>
    );
  }

  if (data.variant === 'core') {
    return (
      <div className="vn vn-core">
        <Handles />
        <div className="vn-core-word">viff</div>
        <div className="vn-core-sub">THE STORE</div>
      </div>
    );
  }

  return (
    <div className="vn vn-stage" style={{ '--acc': accent } as CSSProperties}>
      <Handles />
      <div className="vn-head">
        <span className="vn-k">{data.kicker}</span>
        {data.title}
      </div>
      {data.gate ? (
        <div className="vn-gate">
          <span style={{ color: COLOR.auto }}>● auto</span>
          <span style={{ color: COLOR.ask }}>● ask</span>
          <span style={{ color: COLOR.park }}>● park</span>
        </div>
      ) : (
        <div className="vn-lines">{data.lines?.map((line) => <div key={line}>{line}</div>)}</div>
      )}
      <div className="vn-sub">{data.sub}</div>
    </div>
  );
}

const nodeTypes: NodeTypes = { v: VNode };

const systems: [string, string, number][] = [
  ['GitHub', 'iod github', 0],
  ['Git', 'iod git', 86],
  ['Slack', 'iod slack', 172],
  ['Linear', 'iod linear', 258],
  ['Issues', 'iod git-issue', 344],
];

const nodes: FlowNode[] = [
  ...systems.map<FlowNode>(([title, sub, y]) => ({
    id: title.toLowerCase(),
    type: 'v',
    position: { x: 0, y },
    data: { variant: 'sys', title, sub, accent: COLOR.auto },
  })),
  { id: 'iod', type: 'v', position: { x: 250, y: 150 }, data: { variant: 'stage', kicker: '02', title: 'iod', sub: 'reflects in · acts out', lines: ['mirrors each', "system's state"] } },
  { id: 'store', type: 'v', position: { x: 500, y: 150 }, data: { variant: 'core' } },
  { id: 'charter', type: 'v', position: { x: 760, y: 150 }, data: { variant: 'stage', kicker: '04', title: 'charter', sub: 'every condition must hold', lines: ['when pr.checks = failed', '→ run agent …'] } },
  { id: 'gate', type: 'v', position: { x: 1020, y: 158 }, data: { variant: 'stage', kicker: '05', title: 'gate', sub: 'one per action', gate: true, accent: COLOR.ask } },
  { id: 'action', type: 'v', position: { x: 1260, y: 150 }, data: { variant: 'stage', kicker: '06', title: 'action', sub: 'named · recorded', lines: ['spawn a task', 'ask a person', 'write data'], accent: COLOR.auto } },
];

const forward = (id: string, source: string, target: string): Edge => ({
  id,
  source,
  target,
  sourceHandle: 'sr',
  targetHandle: 'tl',
  animated: true,
  style: { stroke: COLOR.brand, strokeWidth: 1.6 },
  markerEnd: { type: MarkerType.ArrowClosed, color: COLOR.brand, width: 16, height: 16 },
});

// The two return paths. They route out through the open bands above and below
// the row (offset), well clear of the cards, so the label reads on its own.
// smoothstep's `pathOptions` isn't on the generic Edge type, only its subtype.
type SmoothEdge = Edge & { pathOptions?: { offset?: number; borderRadius?: number } };
const feedback = (
  id: string, source: string, target: string,
  sourceHandle: string, targetHandle: string,
  color: string, label: string,
): SmoothEdge => ({
  id, type: 'smoothstep', source, target, sourceHandle, targetHandle,
  animated: true, label,
  pathOptions: { offset: 54, borderRadius: 18 },
  labelStyle: { fill: color, fontFamily: 'ui-monospace, Menlo, monospace', fontSize: 11, letterSpacing: '0.02em' },
  labelBgStyle: { fill: '#0b131b', stroke: COLOR.line, strokeWidth: 1 },
  labelBgPadding: [10, 6], labelBgBorderRadius: 8,
  style: { stroke: color, strokeWidth: 1.6, strokeDasharray: '5 4' },
  markerEnd: { type: MarkerType.ArrowClosed, color, width: 15, height: 15 },
});

const edges: Edge[] = [
  ...systems.map<Edge>(([title]) => ({
    id: `e-${title}`,
    source: title.toLowerCase(),
    target: 'iod',
    sourceHandle: 'sr',
    targetHandle: 'tl',
    animated: true,
    style: { stroke: COLOR.line, strokeWidth: 1.4 },
    markerEnd: { type: MarkerType.ArrowClosed, color: COLOR.line, width: 14, height: 14 },
  })),
  forward('e-is', 'iod', 'store'),
  forward('e-sc', 'store', 'charter'),
  forward('e-cg', 'charter', 'gate'),
  forward('e-ga', 'gate', 'action'),
  feedback('r-writes', 'action', 'store', 'sb', 'tb', COLOR.brand, 'writes data'),
  feedback('r-out', 'action', 'github', 'st', 'tt', COLOR.auto, 'acts back out — a comment, a tag, a PR'),
];

export default function ArchitectureFlow() {
  return (
    <div className="arch-flow">
      <ReactFlow
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        fitView
        fitViewOptions={{ padding: 0.2 }}
        minZoom={0.4}
        maxZoom={1.6}
        proOptions={{ hideAttribution: true }}
        /* a presentation figure, not an editor: no chrome, and the page
           keeps scrolling past it instead of the wheel zooming the canvas */
        nodesDraggable={false}
        nodesConnectable={false}
        elementsSelectable={false}
        zoomOnScroll={false}
        zoomOnDoubleClick={false}
        panOnScroll={false}
        panOnDrag={false}
        preventScrolling={false}
      >
        <Background variant={BackgroundVariant.Dots} gap={26} size={1} color="#223040" />
      </ReactFlow>
    </div>
  );
}
