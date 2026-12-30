// Read-only view of the most recent audit log entries. App offers it only to
// owners and operators, matching the permission enforced by the API.
import { ReloadOutlined } from '@ant-design/icons';
import { Button, Card, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { listAuditLogs } from '../api/client';
import type { AuditEntry } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';

const columns: TableProps<AuditEntry>['columns'] = [
  {
    title: 'Time',
    dataIndex: 'created_at',
    render: (time: string) => new Date(time).toLocaleString(),
  },
  { title: 'Admin', dataIndex: 'admin_username', render: (name: string) => name || '—' },
  {
    title: 'Action',
    dataIndex: 'action',
    render: (action: string) => (
      <Tag color={action === 'auth.login_failed' ? 'error' : 'default'}>{action}</Tag>
    ),
  },
  {
    title: 'Resource',
    key: 'resource',
    render: (_, entry) => `${entry.resource_type} ${entry.resource_id}`.trim(),
  },
  {
    title: 'Details',
    dataIndex: 'payload',
    render: (payload: AuditEntry['payload']) =>
      Object.keys(payload).length > 0 ? (
        <Typography.Text code>{JSON.stringify(payload)}</Typography.Text>
      ) : (
        '—'
      ),
  },
  { title: 'IP address', dataIndex: 'ip_address', render: (ip: string) => ip || '—' },
];

export function AuditLogsPage() {
  const logs = useApi(listAuditLogs);
  return (
    <Flex vertical gap="middle">
      <LoadError what="the audit log" error={logs.error} onRetry={logs.reload} />
      <Card
        title="Recent activity"
        extra={
          <Button icon={<ReloadOutlined />} loading={logs.loading} onClick={logs.reload}>
            Reload
          </Button>
        }
      >
        <Table<AuditEntry>
          rowKey="id"
          columns={columns}
          dataSource={logs.data ?? []}
          loading={logs.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
