// Cluster page: the masters with their election state, the manual transfer of the
// leadership, and the backups of the panel state.
//
// Data flow: both lists are polled, because the leader can change and scheduled backups
// appear without any admin action. Backups stay on the server: they contain credentials, so
// there is no download. The API enforces the permissions, the page merely disables buttons.
import { SafetyCertificateOutlined, SaveOutlined, SwapOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Popconfirm, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createBackup,
  errorMessage,
  listBackups,
  listMasters,
  transferLeadership,
  verifyBackup,
} from '../api/client';
import type { Backup, MasterNode, MasterRole, OffsiteStatus } from '../api/client';
import { LoadError } from '../components/LoadError';
import { formatBytes } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

const POLL_MS = 5000;
/** Slower than the masters: backups are made once a day or by the button. */
const BACKUP_POLL_MS = 30_000;

const OFFSITE_TAGS: Record<OffsiteStatus, { label: MessageKey; color: string }> = {
  disabled: { label: 'Not configured', color: 'default' },
  unknown: { label: 'Unknown', color: 'default' },
  pending: { label: 'Uploading', color: 'processing' },
  uploaded: { label: 'Uploaded', color: 'success' },
  failed: { label: 'Failed, see the panel log', color: 'error' },
};

const ROLE_TAGS: Record<MasterRole, { label: MessageKey; color: string }> = {
  leader: { label: 'LEADER', color: 'green' },
  standby: { label: 'STANDBY', color: 'blue' },
  witness: { label: 'WITNESS', color: 'default' },
};

function BackupsCard() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const backups = useApi(listBackups, BACKUP_POLL_MS);
  const [creating, setCreating] = useState(false);
  const [verifyingId, setVerifyingId] = useState<string | null>(null);

  const create = async () => {
    setCreating(true);
    try {
      const created = await createBackup();
      message.success(t('Created {name}', { name: created.id }));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setCreating(false);
    }
    backups.reload();
  };

  const verify = async (backup: Backup) => {
    setVerifyingId(backup.id);
    try {
      const report = await verifyBackup(backup.id);
      message.success(
        t('The backup is intact. Users: {users}, hosts: {hosts}, nodes: {nodes}, certificates: {certificates}', {
          users: report.users,
          hosts: report.hosts,
          nodes: report.nodes,
          certificates: report.certificates,
        }),
      );
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setVerifyingId(null);
    }
    // Also after a failure, which removes the "verified" mark.
    backups.reload();
  };

  const columns: TableProps<Backup>['columns'] = [
    {
      title: t('Backup'),
      dataIndex: 'id',
      render: (id: string, { sha256 }) => (
        <Tooltip title={sha256 ? `SHA-256: ${sha256}` : t('The checksum file is missing')}>{id}</Tooltip>
      ),
    },
    {
      title: t('Created at'),
      dataIndex: 'created_at',
      render: (at: string) => new Date(at).toLocaleString(locale),
    },
    { title: t('Size'), dataIndex: 'size_bytes', render: (bytes: number) => formatBytes(bytes) },
    {
      title: t('Integrity'),
      dataIndex: 'verified',
      // Not verified does not mean damaged: the mark is lost when the panel restarts.
      render: (verified: boolean) => (
        <Tag color={verified ? 'success' : 'default'}>{verified ? t('Verified') : t('Not verified')}</Tag>
      ),
    },
    {
      title: t('Off-site copy'),
      dataIndex: 'offsite',
      render: (status: OffsiteStatus) => <Tag color={OFFSITE_TAGS[status].color}>{t(OFFSITE_TAGS[status].label)}</Tag>,
    },
    {
      title: '',
      key: 'actions',
      render: (_, backup) => (
        <Button
          size="small"
          icon={<SafetyCertificateOutlined />}
          loading={verifyingId === backup.id}
          disabled={verifyingId !== null}
          onClick={() => void verify(backup)}
        >
          {t('Verify')}
        </Button>
      ),
    },
  ];

  return (
    <>
      <LoadError what={t('backups')} error={backups.error} onRetry={backups.reload} />
      <Card
        id="backups"
        title={t('Backups & Recovery')}
        extra={
          <Button
            type="primary"
            icon={<SaveOutlined />}
            loading={creating}
            disabled={!writable}
            onClick={() => void create()}
          >
            {t('Create Backup Now')}
          </Button>
        }
      >
        <Typography.Paragraph type="secondary">
          {t('The panel saves its state every 24 hours in the backups folder of its data directory. The keys of the cluster CA and of TLS certificates are not included and need a backup of their own.')}
        </Typography.Paragraph>
        <Table<Backup>
          rowKey="id"
          columns={columns}
          dataSource={backups.data ?? []}
          loading={backups.loading && !backups.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </>
  );
}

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
