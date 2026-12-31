// Cluster page: the masters with their election state, the manual transfer of the
// leadership, and the backups of the panel state.
//
// Data flow: the masters are polled, because the leader can change without any admin action. The
// backups are a card of their own (BackupsCard), which the settings of the panel show as well. The
// API enforces the permissions, the page merely disables buttons.
import { SwapOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Popconfirm, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, listMasters, transferLeadership } from '../api/client';
import type { MasterNode, MasterRole } from '../api/client';
import { BackupsCard } from '../components/BackupsCard';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

const POLL_MS = 5000;

const ROLE_TAGS: Record<MasterRole, { label: MessageKey; color: string }> = {
  leader: { label: 'LEADER', color: 'green' },
  standby: { label: 'STANDBY', color: 'blue' },
  witness: { label: 'WITNESS', color: 'default' },
};

export function ClusterPage() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const masters = useApi(listMasters, POLL_MS);
  const [busyId, setBusyId] = useState<string | null>(null);

  const transfer = async (master: MasterNode) => {
    setBusyId(master.id);
    try {
      const leader = await transferLeadership(master.id);
      message.success(t('{name} is now the leader', { name: leader.name }));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
    // Also after a failure, which usually means that the state on screen is outdated.
    masters.reload();
  };

  const columns: TableProps<MasterNode>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    { title: t('Address'), dataIndex: 'address', render: (address: string) => address || '—' },
    {
      title: t('Priority'),
      dataIndex: 'priority',
      // A witness never takes part in the election.
      render: (priority: number, master) => (master.role === 'witness' ? '—' : priority),
    },
    {
      title: t('Role'),
      dataIndex: 'role',
      render: (role: MasterRole) => <Tag color={ROLE_TAGS[role].color}>{t(ROLE_TAGS[role].label)}</Tag>,
    },
    {
      title: t('Health'),
      dataIndex: 'healthy',
      render: (healthy: boolean) => (
        <Tag color={healthy ? 'success' : 'error'}>{healthy ? t('Healthy') : t('No heartbeat')}</Tag>
      ),
    },
    {
      title: t('Patroni lag'),
      dataIndex: 'replication_lag_ms',
      // Only a replica can be behind.
      render: (lag: number, master) => (master.role === 'standby' ? t('{ms} ms', { ms: lag }) : '—'),
    },
    {
      title: t('Last heartbeat'),
      dataIndex: 'last_heartbeat_at',
      render: (at: string | null) => (at ? new Date(at).toLocaleString(locale) : t('Never')),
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
            title={t('Make {name} the leader?', { name: master.name })}
            description={t('It keeps leading regardless of priorities until it fails. The database primary does not change.')}
            okText={t('Transfer')}
            disabled={disabled}
            onConfirm={() => transfer(master)}
          >
            <Button size="small" icon={<SwapOutlined />} disabled={disabled} loading={busyId === master.id}>
              {t('Transfer leadership')}
            </Button>
          </Popconfirm>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('masters')} error={masters.error} onRetry={masters.reload} />
      <Card title={t('Masters')}>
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
      <BackupsCard />
    </Flex>
  );
}
