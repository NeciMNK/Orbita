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

const POLL_MS = 5000;
/** Slower than the masters: backups are made once a day or by the button. */
const BACKUP_POLL_MS = 30_000;

const OFFSITE_TAGS: Record<OffsiteStatus, { label: string; color: string }> = {
  disabled: { label: 'Not configured', color: 'default' },
  unknown: { label: 'Unknown', color: 'default' },
  pending: { label: 'Uploading', color: 'processing' },
  uploaded: { label: 'Uploaded', color: 'success' },
  failed: { label: 'Failed, see the panel log', color: 'error' },
};

const ROLE_TAGS: Record<MasterRole, { label: string; color: string }> = {
  leader: { label: 'LEADER', color: 'green' },
  standby: { label: 'STANDBY', color: 'blue' },
  witness: { label: 'WITNESS', color: 'default' },
};

function BackupsCard() {
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const backups = useApi(listBackups, BACKUP_POLL_MS);
  const [creating, setCreating] = useState(false);
  const [verifyingId, setVerifyingId] = useState<string | null>(null);

  const create = async () => {
    setCreating(true);
    try {
      const created = await createBackup();
      message.success(`Created ${created.id}`);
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
        `The backup is intact: ${report.users} users, ${report.hosts} hosts, ${report.nodes} nodes, ${report.certificates} certificates`,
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
      title: 'Backup',
      dataIndex: 'id',
      render: (id: string, { sha256 }) => (
        <Tooltip title={sha256 ? `SHA-256: ${sha256}` : 'The checksum file is missing'}>{id}</Tooltip>
      ),
    },
    {
      title: 'Created at',
      dataIndex: 'created_at',
      render: (at: string) => new Date(at).toLocaleString(),
    },
    { title: 'Size', dataIndex: 'size_bytes', render: (bytes: number) => formatBytes(bytes) },
    {
      title: 'Integrity',
      dataIndex: 'verified',
      // Not verified does not mean damaged: the mark is lost when the panel restarts.
      render: (verified: boolean) => (
        <Tag color={verified ? 'success' : 'default'}>{verified ? 'Verified' : 'Not verified'}</Tag>
      ),
    },
    {
      title: 'Off-site copy',
      dataIndex: 'offsite',
      render: (status: OffsiteStatus) => <Tag color={OFFSITE_TAGS[status].color}>{OFFSITE_TAGS[status].label}</Tag>,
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
          Verify
        </Button>
      ),
    },
  ];

  return (
    <>
      <LoadError what="backups" error={backups.error} onRetry={backups.reload} />
      <Card
        title="Backups & Recovery"
        extra={
          <Button
            type="primary"
            icon={<SaveOutlined />}
            loading={creating}
            disabled={!writable}
            onClick={() => void create()}
          >
            Create Backup Now
          </Button>
        }
      >
        <Typography.Paragraph type="secondary">
          The panel saves its state every 24 hours in the backups folder of its data directory. The keys of the
          cluster CA and of TLS certificates are not included and need a backup of their own.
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
      <BackupsCard />
    </Flex>
  );
}
