// Topology page: a live SVG diagram with the masters on top and the nodes below.
// The layout is computed here from the snapshot and the available width. The
// nodes page shows the same data as a table.
//
// Lines from a master are control connections, colored by status. Arrows between nodes
// are user traffic (cascades and allowlist relays), colored by kind.
import { Card, Descriptions, Drawer, Empty, Flex, Spin, Tag, Typography } from 'antd';
import { useEffect, useRef, useState } from 'react';
import type { KeyboardEvent, ReactNode } from 'react';
import type {
  ClusterNode,
  TopologyAIExit,
  TopologyMaster,
  TopologyRoute,
  TopologySnapshot,
  TopologyWarp,
} from '../api/client';
import { LoadError } from '../components/LoadError';
import { NodeStatusDot, ROLE_LABELS, STATUS_COLORS, statusLabel } from '../components/NodeStatusDot';
import { formatBytes, formatPercent } from '../format';
import { useTopology } from '../hooks/useTopology';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

const MASTER = { width: 280, height: 124 };
const NODE = { width: 220, height: 112 };
const GAP = 28;
const PADDING = 24;
const LINK_HEIGHT = 110; // space between masters and nodes for the curves
const NODE_ROW_GAP = 60; // space below each row of nodes for the arrows between them

const COLORS = {
  background: '#101114',
  card: '#1c1e23',
  border: '#383b42',
  selected: '#4c8dff',
  track: '#33363d',
  bar: '#4c8dff',
  text: '#f0f0f0',
  muted: '#a6a8ad',
  ai: '#36cfc9',
  warp: '#ff85c0',
};

type RouteKind = 'cascade' | 'relay';

/**
 * Appearance per kind of route. The colors differ from the status colors. The depth of
 * the arc differs too, so two routes between the same nodes do not cover each other.
 */
const ROUTES: Record<RouteKind, { label: MessageKey; color: string; depth: number }> = {
  cascade: { label: 'Cascade', color: '#b37feb', depth: 60 },
  relay: { label: 'Allowlist relay', color: '#69b1ff', depth: 36 },
};

interface Point {
  x: number;
  y: number;
}

/** Splits the items into centered rows and returns the top left corners. */
function placeRows(
  count: number,
  size: { width: number; height: number },
  width: number,
  top: number,
  rowGap = GAP,
): Point[] {
  const perRow = Math.max(1, Math.floor((width - 2 * PADDING + GAP) / (size.width + GAP)));
  return Array.from({ length: count }, (_, index) => {
    const row = Math.floor(index / perRow);
    const inRow = Math.min(perRow, count - row * perRow);
    const rowWidth = inRow * (size.width + GAP) - GAP;
    return {
      x: (width - rowWidth) / 2 + (index % perRow) * (size.width + GAP),
      y: top + row * (size.height + rowGap),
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
  const { t, tx } = useI18n();
  const online = master.status === 'online';
  const color = online ? STATUS_COLORS.online : STATUS_COLORS.offline;
  return (
    <Block {...block} size={MASTER} label={`${t('Master')} ${master.name}, ${tx(master.status)}`}>
      <text x={16} y={28} fontSize={11} letterSpacing={1} fill={COLORS.muted}>
        {t('Master').toUpperCase()}
      </text>
      <text x={16} y={50} fontSize={16} fontWeight={600} fill={COLORS.text}>
        {shorten(master.name, 26)}
      </text>
      <rect x={MASTER.width - 92} y={14} width={76} height={20} rx={10} fill="none" stroke={color} />
      <circle cx={MASTER.width - 80} cy={24} r={4} fill={color} />
      <text x={MASTER.width - 71} y={28} fontSize={10} fontWeight={600} fill={COLORS.text}>
        {tx(master.status).toUpperCase()}
      </text>
      <Bar x={16} y={76} width={MASTER.width - 32} label="CPU" percent={master.cpu_percent} />
      <Bar x={16} y={100} width={MASTER.width - 32} label="RAM" percent={master.ram_percent} />
    </Block>
  );
}

interface BadgeProps {
  /** Right edge, because badges are lined up from the right. */
  right: number;
  width: number;
  text: string;
  color: string;
  filled: boolean;
}

function Badge({ right, width, text, color, filled }: BadgeProps) {
  return (
    <g transform={`translate(${right - width} 85)`}>
      <rect width={width} height={18} rx={9} fill={filled ? color : 'none'} stroke={color} />
      <text
        x={width / 2}
        y={13}
        fontSize={10}
        fontWeight={600}
        textAnchor="middle"
        fill={filled ? COLORS.background : color}
      >
        {text}
      </text>
    </g>
  );
}

const WARP_BADGE_WIDTH = 46;
const AI_BADGE_WIDTH = 28;

interface NodeBlockProps extends Omit<BlockProps, 'size' | 'label' | 'children'> {
  node: ClusterNode;
  /** Set if the node is a possible exit for AI domains. */
  aiExit: TopologyAIExit | undefined;
  /** Set if WARP is on. */
  warp: TopologyWarp | undefined;
}

function aiText(aiExit: TopologyAIExit): MessageKey {
  return aiExit.active ? 'active AI exit' : 'standby AI exit';
}

function warpText(warp: TopologyWarp): MessageKey {
  return warp.mode === 'all' ? 'WARP for all traffic' : 'WARP for selected domains';
}

function NodeBlock({ node, aiExit, warp, ...block }: NodeBlockProps) {
  const { t } = useI18n();
  const status = t(statusLabel(node.status, node.enrolled));
  const offline = node.status === 'offline';
  // The label spells out the badges, whose fill alone tells active from standby.
  const label = [`${t('Node')} ${node.name}`, status, aiExit && t(aiText(aiExit)), warp && t(warpText(warp))]
    .filter(Boolean)
    .join(', ');
  const right = NODE.width - 14;
  return (
    <Block {...block} size={NODE} label={label}>
      {warp && (
        <Badge right={right} width={WARP_BADGE_WIDTH} text="WARP" color={COLORS.warp} filled={warp.mode === 'all'} />
      )}
      {aiExit && (
        <Badge
          right={warp ? right - WARP_BADGE_WIDTH - 6 : right}
          width={AI_BADGE_WIDTH}
          text="AI"
          color={COLORS.ai}
          filled={aiExit.active}
        />
      )}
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
        {status} · {t(ROLE_LABELS[node.role])}
      </text>
      <Bar
        x={14}
        y={72}
        width={NODE.width - 28}
        label={t('Load')}
        percent={offline ? undefined : node.load_score * 100}
      />
      <text x={14} y={98} fontSize={11} fill={COLORS.muted}>
        {/* Short enough to leave room for both badges. */}
        {offline ? t('No current data') : t('{count} online', { count: node.online_users })}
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

/**
 * Returns the path between two nodes, given their top left corners. Within a row it is
 * an arc below the cards, otherwise an S-curve between the facing edges.
 */
function routePath(from: Point, to: Point, depth: number): string {
  const startX = from.x + NODE.width / 2;
  const endX = to.x + NODE.width / 2;
  if (from.y === to.y) {
    const bottom = from.y + NODE.height;
    return `M ${startX} ${bottom} C ${startX} ${bottom + depth}, ${endX} ${bottom + depth}, ${endX} ${bottom}`;
  }
  const down = from.y < to.y;
  const startY = down ? from.y + NODE.height : from.y;
  const endY = down ? to.y : to.y + NODE.height;
  const middle = (startY + endY) / 2;
  return `M ${startX} ${startY} C ${startX} ${middle}, ${endX} ${middle}, ${endX} ${endY}`;
}

interface RouteLinesProps {
  kind: RouteKind;
  routes: TopologyRoute[];
  corners: Map<string, Point>;
}

/** Arrows from the entry or relay node to the exit node. */
function RouteLines({ kind, routes, corners }: RouteLinesProps) {
  const { t } = useI18n();
  const { label, color, depth } = ROUTES[kind];
  const markerId = `arrow-${kind}`;
  return (
    <g>
      <defs>
        <marker id={markerId} viewBox="0 0 8 8" refX={7} refY={4} markerWidth={8} markerHeight={8} orient="auto" markerUnits="userSpaceOnUse">
          <path d="M 0 0 L 8 4 L 0 8 z" fill={color} />
        </marker>
      </defs>
      {routes.map((route) => {
        const from = corners.get(route.source);
        const to = corners.get(route.target);
        if (!from || !to) return null;
        const offline = route.status === 'offline';
        return (
          <path
            key={`${route.id}-${route.target}`}
            d={routePath(from, to, depth)}
            fill="none"
            stroke={color}
            strokeWidth={2}
            strokeOpacity={offline ? 0.5 : 0.95}
            // Dashes mean "broken" here as well as for the control connections.
            strokeDasharray={offline ? '5 6' : undefined}
            markerEnd={`url(#${markerId})`}
          >
            <title>{`${t(label)} ${route.name}: ${t(route.status)}`}</title>
          </path>
        );
      })}
    </g>
  );
}

/** Explains the arrows and badges, but only those that occur. */
function Legend({ snapshot }: { snapshot: TopologySnapshot }) {
  const { t } = useI18n();
  const line = (kind: RouteKind) => (
    <Flex key={kind} align="center" gap={6}>
      <span aria-hidden style={{ width: 20, height: 2, background: ROUTES[kind].color }} />
      <Typography.Text type="secondary">{t(ROUTES[kind].label)}</Typography.Text>
    </Flex>
  );
  return (
    <Flex wrap gap="middle">
      {snapshot.cascade_links.length > 0 && line('cascade')}
      {snapshot.relay_links.length > 0 && line('relay')}
      {snapshot.ai_exits.length > 0 && (
        <Typography.Text type="secondary">
          <span style={{ color: COLORS.ai }}>AI</span>: {t('exit for AI domains, filled if active')}
        </Typography.Text>
      )}
      {snapshot.warp_nodes.length > 0 && (
        <Typography.Text type="secondary">
          <span style={{ color: COLORS.warp }}>WARP</span>: {t('filled if used for all traffic')}
        </Typography.Text>
      )}
    </Flex>
  );
}

interface DiagramProps {
  snapshot: TopologySnapshot;
  selectedId: string | null;
  onSelect: (id: string) => void;
}

function Diagram({ snapshot, selectedId, onSelect }: DiagramProps) {
  const { t } = useI18n();
  const { ref, width: available } = useWidth();
  // Narrower screens scroll instead of cutting off the master block.
  const width = Math.max(available, MASTER.width + 2 * PADDING);
  const { masters, nodes, links } = snapshot;

  const masterPoints = placeRows(masters.length, MASTER, width, PADDING);
  const mastersBottom = Math.max(PADDING, ...masterPoints.map(({ y }) => y + MASTER.height));
  const nodePoints = placeRows(nodes.length, NODE, width, mastersBottom + LINK_HEIGHT, NODE_ROW_GAP);
  // The gap below the last row holds the arcs between its nodes.
  const height = Math.max(mastersBottom, ...nodePoints.map(({ y }) => y + NODE.height)) + NODE_ROW_GAP;
  const corners = new Map(nodes.map((node, index): [string, Point] => [node.id, nodePoints[index]]));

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
        <svg width={width} height={height} role="group" aria-label={t('Cluster topology')} style={{ display: 'block' }}>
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
          <RouteLines kind="cascade" routes={snapshot.cascade_links} corners={corners} />
          <RouteLines kind="relay" routes={snapshot.relay_links} corners={corners} />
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
              aiExit={snapshot.ai_exits.find(({ node_id }) => node_id === node.id)}
              warp={snapshot.warp_nodes.find(({ node_id }) => node_id === node.id)}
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

function NodeDetails({ node, snapshot }: { node: ClusterNode; snapshot: TopologySnapshot }) {
  const { t, locale } = useI18n();
  const current = (text: string) => (node.status === 'offline' ? '—' : text);
  const nameOf = (id: string) => snapshot.nodes.find((other) => other.id === id)?.name ?? id;
  const aiExit = snapshot.ai_exits.find(({ node_id }) => node_id === node.id);
  const warp = snapshot.warp_nodes.find(({ node_id }) => node_id === node.id);
  const homes = snapshot.home_networks.filter(({ node_id }) => node_id === node.id);
  const routes = [
    ...snapshot.cascade_links.map((route) => ({ ...route, kind: t(ROUTES.cascade.label) })),
    ...snapshot.relay_links.map((route) => ({ ...route, kind: t(ROUTES.relay.label) })),
  ].filter(({ source, target }) => source === node.id || target === node.id);
  return (
    <Descriptions
      column={1}
      size="small"
      items={[
        {
          key: 'status',
          label: t('Status'),
          children: <NodeStatusDot status={node.status} enrolled={node.enrolled} />,
        },
        { key: 'role', label: t('Role'), children: t(ROLE_LABELS[node.role]) },
        { key: 'country', label: t('Country'), children: node.country_code || '—' },
        {
          key: 'address',
          label: t('Address'),
          children:
            node.address && node.remote_ip && node.address !== node.remote_ip
              ? `${node.address} (${node.remote_ip})`
              : node.address || node.remote_ip || '—',
        },
        ...(aiExit ? [{ key: 'ai', label: t('AI domains'), children: t(aiText(aiExit)) }] : []),
        ...(warp ? [{ key: 'warp', label: 'WARP', children: t(warpText(warp)) }] : []),
        ...(homes.length > 0
          ? [
              {
                key: 'homes',
                label: t('Home networks'),
                children: homes.map(({ name, subnets }) => `${name} (${subnets.join(', ')})`).join('; '),
              },
            ]
          : []),
        ...(routes.length > 0
          ? [
              {
                key: 'routes',
                label: t('Routes'),
                children: (
                  <Flex vertical>
                    {routes.map((route) => (
                      <span key={`${route.id}-${route.target}`}>
                        {route.kind} {route.name}: {nameOf(route.source)} → {nameOf(route.target)}
                      </span>
                    ))}
                  </Flex>
                ),
              },
            ]
          : []),
        { key: 'cpu', label: 'CPU', children: current(formatPercent(node.cpu_percent)) },
        { key: 'ram', label: 'RAM', children: current(formatPercent(node.ram_percent)) },
        { key: 'load', label: t('Load score'), children: current(node.load_score.toFixed(2)) },
        { key: 'users', label: t('Users online'), children: current(String(node.online_users)) },
        {
          key: 'traffic',
          label: t('Traffic'),
          children: `↑ ${formatBytes(node.uplink_bytes)} / ↓ ${formatBytes(node.downlink_bytes)}`,
        },
        {
          key: 'config',
          label: t('Config'),
          children: t('v{applied} applied, v{desired} desired', { applied: node.applied_config_version, desired: node.desired_config_version }),
        },
        ...(node.config_error
          ? [
              {
                key: 'error',
                label: t('Config error'),
                children: <Typography.Text type="danger">{node.config_error}</Typography.Text>,
              },
            ]
          : []),
        { key: 'version', label: t('Agent'), children: node.agent_version || '—' },
        {
          key: 'seen',
          label: t('Last seen'),
          children: node.last_seen_at ? new Date(node.last_seen_at).toLocaleString(locale) : t('Never'),
        },
      ]}
    />
  );
}

function MasterDetails({ master, snapshot }: { master: TopologyMaster; snapshot: TopologySnapshot }) {
  const { t, tx } = useI18n();
  const election = snapshot.cluster_masters.find(({ id }) => id === master.id);
  return (
    <Descriptions
      column={1}
      size="small"
      items={[
        { key: 'status', label: t('Status'), children: tx(master.status) },
        ...(election
          ? [{ key: 'role', label: t('Role'), children: t('{role}, priority {priority}', { role: t(election.role), priority: election.priority }) }]
          : []),
        { key: 'version', label: t('Version'), children: master.version || '—' },
        { key: 'cpu', label: 'CPU', children: formatPercent(master.cpu_percent) },
        { key: 'ram', label: 'RAM', children: formatPercent(master.ram_percent) },
      ]}
    />
  );
}

export function TopologyPage() {
  const { t, locale } = useI18n();
  const { data, error, live } = useTopology();
  // Keep only the ID, so that the open drawer shows live values.
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const node = data?.nodes.find(({ id }) => id === selectedId);
  const master = data?.masters.find(({ id }) => id === selectedId);

  return (
    <Flex vertical gap="middle">
      {/* The hook retries by itself; the button is for the impatient. */}
      <LoadError what={t('the topology')} error={error} onRetry={() => window.location.reload()} />
      <Card
        title={t('Cluster topology')}
        extra={
          data && (
            <Flex align="center" gap="small">
              <Typography.Text type="secondary">
                {new Date(data.generated_at).toLocaleTimeString(locale)}
              </Typography.Text>
              <Tag color={live ? 'success' : 'warning'}>{live ? t('Live') : t('Polling')}</Tag>
            </Flex>
          )
        }
      >
        {data ? (
          <Flex vertical gap="middle">
            <Diagram snapshot={data} selectedId={selectedId} onSelect={setSelectedId} />
            <Legend snapshot={data} />
            {data.nodes.length === 0 && (
              <Empty description={t('No nodes yet. Add the first one on the Nodes page.')} />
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
        {node && data && <NodeDetails node={node} snapshot={data} />}
        {master && data && <MasterDetails master={master} snapshot={data} />}
      </Drawer>
    </Flex>
  );
}
