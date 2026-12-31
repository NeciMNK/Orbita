// Card with the backups of the panel state, shown on the cluster page and in the panel settings.
//
// Data flow: the list is polled, because scheduled backups appear without any admin action. Backups
// stay on the server: they contain credentials, so there is no download. The API enforces the
// permissions, the card merely disables buttons.
import { SafetyCertificateOutlined, SaveOutlined } from '@ant-design/icons';
import { App, Button, Card, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createBackup, errorMessage, listBackups, verifyBackup } from '../api/client';
import type { Backup, OffsiteStatus } from '../api/client';
import { formatBytes } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { LoadError } from './LoadError';

/** Slow, as backups are made once a day or by the button. */
const BACKUP_POLL_MS = 30_000;

const OFFSITE_TAGS: Record<OffsiteStatus, { label: MessageKey; color: string }> = {
  disabled: { label: 'Not configured', color: 'default' },
  unknown: { label: 'Unknown', color: 'default' },
  pending: { label: 'Uploading', color: 'processing' },
  uploaded: { label: 'Uploaded', color: 'success' },
  failed: { label: 'Failed, see the panel log', color: 'error' },
};

/** Lists the backups, creates one on demand and verifies their checksums. */
export function BackupsCard() {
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
