// Topology page: a live SVG diagram with the masters on top and the nodes below.
// The layout is computed here from the snapshot and the available width. The
// nodes page shows the same data as a table.
import { Card, Descriptions, Drawer, Empty, Flex, Spin, Tag, Typography } from 'antd';
import { useEffect, useRef, useState } from 'react';
import type { KeyboardEvent, ReactNode } from 'react';
import type { ClusterNode, TopologyMaster, TopologySnapshot } from '../api/client';
import { LoadError } from '../components/LoadError';
import { NodeStatusDot, ROLE_LABELS, STATUS_COLORS, statusLabel } from '../components/NodeStatusDot';
import { formatBytes, formatPercent } from '../format';
import { useTopology } from '../hooks/useTopology';

const MASTER = { width: 280, height: 124 };
const NODE = { width: 220, height: 112 };
const GAP = 28;
const PADDING = 24;
const LINK_HEIGHT = 110; // space between masters and nodes for the curves

const COLORS = {
  background: '#101114',
  card: '#1c1e23',
  border: '#383b42',
  selected: '#4c8dff',
  track: '#33363d',
  bar: '#4c8dff',
  text: '#f0f0f0',
  muted: '#a6a8ad',
};

interface Point {
  x: number;
  y: number;
}

/** Splits the items into centered rows and returns the top left corners. */
function placeRows(count: number, size: { width: number; height: number }, width: number, top: number): Point[] {
  const perRow = Math.max(1, Math.floor((width - 2 * PADDING + GAP) / (size.width + GAP)));
  return Array.from({ length: count }, (_, index) => {
    const row = Math.floor(index / perRow);
    const inRow = Math.min(perRow, count - row * perRow);
    const rowWidth = inRow * (size.width + GAP) - GAP;
    return {
      x: (width - rowWidth) / 2 + (index % perRow) * (size.width + GAP),
      y: top + row * (size.height + GAP),
    };
  });
}

function shorten(text: string, length: number): string {
  const characters = Array.from(text);
  return characters.length > length ? `${characters.slice(0, length - 1).join('')}…` : text;
}

interface BarProps {
  x: number;
  y: number;
  width: number;
  label: string;
  /** undefined if there is no current value. */
  percent: number | undefined;
}

function Bar({ x, y, width, label, percent }: BarProps) {
  const trackX = x + 36;
  const trackWidth = width - 36 - 42;
  return (
    <g>
      <text x={x} y={y + 4} fontSize={11} fill={COLORS.muted}>
        {label}
      </text>
      <rect x={trackX} y={y - 3} width={trackWidth} height={6} rx={3} fill={COLORS.track} />
      {percent !== undefined && percent > 0 && (
        <rect
          x={trackX}
          y={y - 3}
          width={Math.max(6, (trackWidth * Math.min(percent, 100)) / 100)}
          height={6}
          rx={3}
          fill={COLORS.bar}
          style={{ transition: 'width 0.6s ease' }}
        />
      )}
      <text x={x + width} y={y + 4} fontSize={11} textAnchor="end" fill={COLORS.text}>
        {percent === undefined ? '—' : formatPercent(percent)}
      </text>
    </g>
  );
}

interface BlockProps {
  at: Point;
  size: { width: number; height: number };
  label: string;
  selected: boolean;
  onSelect: () => void;
  children: ReactNode;
}

/** A clickable card that also works with the keyboard. */
function Block({ at, size, label, selected, onSelect, children }: BlockProps) {
  const [focused, setFocused] = useState(false);
  const handleKey = (event: KeyboardEvent) => {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault(); // the space bar would scroll the page
      onSelect();
    }
  };
  const highlighted = selected || focused;
  return (
    <g
      transform={`translate(${at.x} ${at.y})`}
      role="button"
      tabIndex={0}
      aria-label={label}
      onClick={onSelect}
      onKeyDown={handleKey}
      onFocus={() => setFocused(true)}
      onBlur={() => setFocused(false)}
      style={{ cursor: 'pointer', outline: 'none' }}
    >
      <title>{label}</title>
      <rect
        width={size.width}
        height={size.height}
        rx={12}
        fill={COLORS.card}
        stroke={highlighted ? COLORS.selected : COLORS.border}
        strokeWidth={highlighted ? 2 : 1}
      />
      {children}
    </g>
  );
}

function MasterBlock({ master, ...block }: { master: TopologyMaster } & Omit<BlockProps, 'size' | 'label' | 'children'>) {
  const online = master.status === 'online';
  const color = online ? STATUS_COLORS.online : STATUS_COLORS.offline;
  return (
    <Block {...block} size={MASTER} label={`Master ${master.name}, ${master.status}`}>
      <text x={16} y={28} fontSize={11} letterSpacing={1} fill={COLORS.muted}>
        MASTER
      </text>
      <text x={16} y={50} fontSize={16} fontWeight={600} fill={COLORS.text}>
        {shorten(master.name, 26)}
      </text>
      <rect x={MASTER.width - 92} y={14} width={76} height={20} rx={10} fill="none" stroke={color} />
      <circle cx={MASTER.width - 80} cy={24} r={4} fill={color} />
      <text x={MASTER.width - 71} y={28} fontSize={10} fontWeight={600} fill={COLORS.text}>
        {master.status.toUpperCase()}
      </text>
      <Bar x={16} y={76} width={MASTER.width - 32} label="CPU" percent={master.cpu_percent} />
      <Bar x={16} y={100} width={MASTER.width - 32} label="RAM" percent={master.ram_percent} />
    </Block>
  );
}

function NodeBlock({ node, ...block }: { node: ClusterNode } & Omit<BlockProps, 'size' | 'label' | 'children'>) {
  const status = statusLabel(node.status, node.enrolled);
  const offline = node.status === 'offline';
  return (
    <Block {...block} size={NODE} label={`Node ${node.name}, ${status}`}>
      <circle
        cx={20}
        cy={24}
        r={5}
        fill={node.enrolled ? STATUS_COLORS[node.status] : 'none'}
        stroke={node.enrolled ? STATUS_COLORS[node.status] : COLORS.muted}
        strokeWidth={2}
      />
      <text x={34} y={29} fontSize={14} fontWeight={600} fill={COLORS.text}>
        {shorten(node.name, 18)}
      </text>
      <text x={NODE.width - 14} y={29} fontSize={12} textAnchor="end" fill={COLORS.muted}>
        {node.country_code}
      </text>
      <text x={14} y={52} fontSize={11} fill={COLORS.muted}>
        {status} · {ROLE_LABELS[node.role]}
      </text>
      <Bar
        x={14}
        y={72}
        width={NODE.width - 28}
        label="Load"
        percent={offline ? undefined : node.load_score * 100}
      />
      <text x={14} y={98} fontSize={11} fill={COLORS.muted}>
        {offline ? 'No current data' : `${node.online_users} users online`}
      </text>
    </Block>
  );
}

/** Returns the element width, so that the diagram can use all of it. */
function useWidth() {
  const ref = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useEffect(() => {
    const element = ref.current;
    if (!element) return undefined;
    const observer = new ResizeObserver(([entry]) => setWidth(entry.contentRect.width));
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return { ref, width };
}

interface DiagramProps {
  snapshot: TopologySnapshot;
  selectedId: string | null;
  onSelect: (id: string) => void;
}

function Diagram({ snapshot, selectedId, onSelect }: DiagramProps) {
  const { ref, width: available } = useWidth();
  // Narrower screens scroll instead of cutting off the master block.
  const width = Math.max(available, MASTER.width + 2 * PADDING);
  const { masters, nodes, links } = snapshot;

  const masterPoints = placeRows(masters.length, MASTER, width, PADDING);
  const mastersBottom = Math.max(PADDING, ...masterPoints.map(({ y }) => y + MASTER.height));
  const nodePoints = placeRows(nodes.length, NODE, width, mastersBottom + LINK_HEIGHT);
  const height = Math.max(mastersBottom, ...nodePoints.map(({ y }) => y + NODE.height)) + PADDING;

  const starts = new Map(
    masters.map((master, index): [string, Point] => [
      master.id,
      { x: masterPoints[index].x + MASTER.width / 2, y: masterPoints[index].y + MASTER.height },
    ]),
  );
  const ends = new Map(
    nodes.map((node, index): [string, Point] => [
      node.id,
      { x: nodePoints[index].x + NODE.width / 2, y: nodePoints[index].y },
    ]),
  );

  return (
    <div ref={ref} style={{ overflowX: 'auto', background: COLORS.background, borderRadius: 12 }}>
      {available > 0 && (
        <svg width={width} height={height} role="group" aria-label="Cluster topology" style={{ display: 'block' }}>
          {/* Links come first, so that the cards cover them. */}
          {links.map((link) => {
            const start = starts.get(link.source);
            const end = ends.get(link.target);
            if (!start || !end) return null;
            // Vertical tangents at both ends give a smooth S-curve.
            const middle = (start.y + end.y) / 2;
            return (
              <path
                key={`${link.source}-${link.target}`}
                d={`M ${start.x} ${start.y} C ${start.x} ${middle}, ${end.x} ${middle}, ${end.x} ${end.y}`}
                fill="none"
                stroke={STATUS_COLORS[link.status]}
                strokeWidth={2}
                strokeOpacity={link.status === 'offline' ? 0.45 : 0.8}
                // The dashes show a broken link without relying on color.
                strokeDasharray={link.status === 'offline' ? '5 6' : undefined}
              />
            );
          })}
          {masters.map((master, index) => (
            <MasterBlock
              key={master.id}
              master={master}
              at={masterPoints[index]}
              selected={selectedId === master.id}
              onSelect={() => onSelect(master.id)}
            />
          ))}
          {nodes.map((node, index) => (
            <NodeBlock
              key={node.id}
              node={node}
              at={nodePoints[index]}
              selected={selectedId === node.id}
              onSelect={() => onSelect(node.id)}
            />
          ))}
        </svg>
      )}
    </div>
  );
}

function NodeDetails({ node }: { node: ClusterNode }) {
  const current = (text: string) => (node.status === 'offline' ? '—' : text);
  return (
    <Descriptions
      column={1}
      size="small"
      items={[
        {
          key: 'status',
          label: 'Status',
          children: <NodeStatusDot status={node.status} enrolled={node.enrolled} />,
        },
        { key: 'role', label: 'Role', children: ROLE_LABELS[node.role] },
        { key: 'country', label: 'Country', children: node.country_code || '—' },
        { key: 'address', label: 'Address', children: node.address || '—' },
        { key: 'cpu', label: 'CPU', children: current(formatPercent(node.cpu_percent)) },
        { key: 'ram', label: 'RAM', children: current(formatPercent(node.ram_percent)) },
        { key: 'load', label: 'Load score', children: current(node.load_score.toFixed(2)) },
        { key: 'users', label: 'Users online', children: current(String(node.online_users)) },
        {
          key: 'traffic',
          label: 'Traffic',
          children: `↑ ${formatBytes(node.uplink_bytes)} / ↓ ${formatBytes(node.downlink_bytes)}`,
        },
        {
          key: 'config',
          label: 'Config',
          children: `v${node.applied_config_version} applied, v${node.desired_config_version} desired`,
        },
        ...(node.config_error
          ? [
              {
                key: 'error',
                label: 'Config error',
                children: <Typography.Text type="danger">{node.config_error}</Typography.Text>,
              },
            ]
          : []),
        { key: 'version', label: 'Agent', children: node.agent_version || '—' },
        {
          key: 'seen',
          label: 'Last seen',
          children: node.last_seen_at ? new Date(node.last_seen_at).toLocaleString() : 'Never',
        },
      ]}
    />
  );
}

function MasterDetails({ master }: { master: TopologyMaster }) {
  return (
    <Descriptions
      column={1}
      size="small"
      items={[
        { key: 'status', label: 'Status', children: master.status },
        { key: 'version', label: 'Version', children: master.version || '—' },
        { key: 'cpu', label: 'CPU', children: formatPercent(master.cpu_percent) },
        { key: 'ram', label: 'RAM', children: formatPercent(master.ram_percent) },
      ]}
    />
  );
}

export function TopologyPage() {
  const { data, error, live } = useTopology();
  // Keep only the ID, so that the open drawer shows live values.
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const node = data?.nodes.find(({ id }) => id === selectedId);
  const master = data?.masters.find(({ id }) => id === selectedId);

  return (
    <Flex vertical gap="middle">
      {/* The hook retries by itself; the button is for the impatient. */}
      <LoadError what="the topology" error={error} onRetry={() => window.location.reload()} />
      <Card
        title="Cluster topology"
        extra={
          data && (
            <Flex align="center" gap="small">
              <Typography.Text type="secondary">
                {new Date(data.generated_at).toLocaleTimeString()}
              </Typography.Text>
              <Tag color={live ? 'success' : 'warning'}>{live ? 'Live' : 'Polling'}</Tag>
            </Flex>
          )
        }
      >
        {data ? (
          <Flex vertical gap="middle">
            <Diagram snapshot={data} selectedId={selectedId} onSelect={setSelectedId} />
            {data.nodes.length === 0 && (
              <Empty description="No nodes yet. Add the first one on the Nodes page." />
            )}
          </Flex>
        ) : (
          error === undefined && (
            <Flex justify="center" style={{ padding: 48 }}>
              <Spin size="large" />
            </Flex>
          )
        )}
      </Card>
      <Drawer
        open={node !== undefined || master !== undefined}
        title={node?.name ?? master?.name}
        onClose={() => setSelectedId(null)}
        // Keep the diagram usable, to compare nodes one after another.
        mask={false}
      >
        {node && <NodeDetails node={node} />}
        {master && <MasterDetails master={master} />}
      </Drawer>
    </Flex>
  );
}
