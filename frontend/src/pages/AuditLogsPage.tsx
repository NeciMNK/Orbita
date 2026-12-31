// Read-only view of the most recent audit log entries. App offers it only to
// owners and operators, matching the permission enforced by the API.
import { ReloadOutlined } from '@ant-design/icons';
import { Button, Card, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { listAuditLogs } from '../api/client';
import type { AuditEntry } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';

function auditColumns(t: Translate, locale: string): TableProps<AuditEntry>['columns'] {
  return [
  {
    title: t('Time'),
    dataIndex: 'created_at',
    render: (time: string) => new Date(time).toLocaleString(locale),
  },
  { title: t('Admin'), dataIndex: 'admin_username', render: (name: string) => name || '—' },
  {
    title: t('Action'),
    dataIndex: 'action',
    render: (action: string) => (
      <Tag color={action === 'auth.login_failed' ? 'error' : 'default'}>{action}</Tag>
    ),
  },
  {
    title: t('Resource'),
    key: 'resource',
    render: (_, entry) => `${entry.resource_type} ${entry.resource_id}`.trim(),
  },
  {
    title: t('Details'),
    dataIndex: 'payload',
    render: (payload: AuditEntry['payload']) =>
      Object.keys(payload).length > 0 ? (
        <Typography.Text code>{JSON.stringify(payload)}</Typography.Text>
      ) : (
        '—'
      ),
  },
  { title: t('IP address'), dataIndex: 'ip_address', render: (ip: string) => ip || '—' },
  ];
}

export function AuditLogsPage() {
  const { t, locale } = useI18n();
  const logs = useApi(listAuditLogs);
  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the audit log')} error={logs.error} onRetry={logs.reload} />
      <Card
        title={t('Recent activity')}
        extra={
          <Button icon={<ReloadOutlined />} loading={logs.loading} onClick={logs.reload}>
            {t('Reload')}
          </Button>
        }
      >
        <Table<AuditEntry>
          rowKey="id"
          columns={auditColumns(t, locale)}
          dataSource={logs.data ?? []}
          loading={logs.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
