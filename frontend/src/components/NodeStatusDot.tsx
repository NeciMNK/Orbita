// Node status presentation shared by the nodes table and the topology diagram.
import { Flex } from 'antd';
import type { NodeRole, NodeStatus } from '../api/client';

export const STATUS_COLORS: Record<NodeStatus, string> = {
  online: '#0aac23',
  degraded: '#fbb315',
  offline: '#dc3c3d',
};

export const ROLE_LABELS: Record<NodeRole, string> = {
  direct: 'Direct',
  wl_relay: 'Allowlist relay',
  gaming: 'Gaming',
};

/** The status text, distinguishing nodes that never joined from lost ones. */
export function statusLabel(status: NodeStatus, enrolled: boolean): string {
  return enrolled ? status : 'not joined';
}

interface NodeStatusDotProps {
  status: NodeStatus;
  enrolled: boolean;
}

/** A colored dot, always with text, because color alone is not accessible. */
export function NodeStatusDot({ status, enrolled }: NodeStatusDotProps) {
  return (
    <Flex align="center" gap={8}>
      <span
        aria-hidden
        style={{
          width: 10,
          height: 10,
          borderRadius: '50%',
          flex: 'none',
          background: enrolled ? STATUS_COLORS[status] : 'transparent',
          border: `2px solid ${enrolled ? STATUS_COLORS[status] : '#8c8c8c'}`,
        }}
      />
      {statusLabel(status, enrolled)}
    </Flex>
  );
}
