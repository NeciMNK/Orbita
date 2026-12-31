// Cluster page: the masters with their election state, and the manual transfer of the
// leadership.
//
// Data flow: the list is polled, because the leader can change without any admin action.
// Only owners may transfer; the API enforces this, the page merely disables the button.
import { SwapOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Popconfirm, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, listMasters, transferLeadership } from '../api/client';
import type { MasterNode, MasterRole } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';

const POLL_MS = 5000;

const ROLE_TAGS: Record<MasterRole, { label: string; color: string }> = {
  leader: { label: 'LEADER', color: 'green' },
  standby: { label: 'STANDBY', color: 'blue' },
  witness: { label: 'WITNESS', color: 'default' },
};

export function ClusterPage() {
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const masters = useApi(listMasters, POLL_MS);
  const [busyId, setBusyId] = useState<string | null>(null);

  const transfer = async (master: MasterNode) => {
    setBusyId(master.id);
    try {
      const leader = await transferLeadership(master.id);
      message.success(`${leader.name} is now the leader`);
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
    // Also after a failure, which usually means that the state on screen is outdated.
    masters.reload();
  };

  const columns: TableProps<MasterNode>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    { title: 'Address', dataIndex: 'address', render: (address: string) => address || '—' },
    {
      title: 'Priority',
      dataIndex: 'priority',
      // A witness never takes part in the election.
      render: (priority: number, master) => (master.role === 'witness' ? '—' : priority),
    },
    {
      title: 'Role',
      dataIndex: 'role',
      render: (role: MasterRole) => <Tag color={ROLE_TAGS[role].color}>{ROLE_TAGS[role].label}</Tag>,
    },
    {
      title: 'Health',
      dataIndex: 'healthy',
      render: (healthy: boolean) => (
        <Tag color={healthy ? 'success' : 'error'}>{healthy ? 'Healthy' : 'No heartbeat'}</Tag>
      ),
    },
    {
      title: 'Patroni lag',
      dataIndex: 'replication_lag_ms',
      // Only a replica can be behind.
      render: (lag: number, master) => (master.role === 'standby' ? `${lag} ms` : '—'),
    },
    {
      title: 'Last heartbeat',
      dataIndex: 'last_heartbeat_at',
      render: (at: string | null) => (at ? new Date(at).toLocaleString() : 'Never'),
    },
    {
      title: '',
      key: 'actions',
      render: (_, master) => {
        if (master.role !== 'standby') return null;
        // One at a time, so that a second click cannot overtake the first.
        const disabled = !owner || !master.healthy || busyId !== null;
        return (
          <Popconfirm
            title={`Make ${master.name} the leader?`}
            description="It keeps leading regardless of priorities until it fails. The database primary does not change."
            okText="Transfer"
            disabled={disabled}
            onConfirm={() => transfer(master)}
          >
            <Button size="small" icon={<SwapOutlined />} disabled={disabled} loading={busyId === master.id}>
              Transfer leadership
            </Button>
          </Popconfirm>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="masters" error={masters.error} onRetry={masters.reload} />
      <Card title="Masters">
        <Table<MasterNode>
          rowKey="id"
          columns={columns}
          dataSource={masters.data ?? []}
          // Not for every poll, which would make the table flicker.
          loading={masters.loading && !masters.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
