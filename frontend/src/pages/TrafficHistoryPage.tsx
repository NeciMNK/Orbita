// Traffic history page: archived traffic by month, in total and for each user.
//
// Data flow: the API has the history of single users only, so the page loads the users first and
// then their histories, a few at a time. The current month is not part of them until it ends or an
// owner resets the counters.
import { ReloadOutlined, UndoOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Empty,
  Flex,
  Popconfirm,
  Row,
  Select,
  Space,
  Statistic,
  Table,
  Tooltip,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useCallback, useState } from 'react';
import { errorMessage, getTrafficHistory, listUsers, resetMonthlyTraffic } from '../api/client';
import type { TrafficPeriod, User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { formatBytes } from '../format';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';

/** Each user costs one request, hence the limits on their number and concurrency. */
const MAX_USERS = 200;
const CONCURRENCY = 6;
/** Months shown as cards; the table has all of them. */
const MONTH_CARDS = 4;

interface HistoryRow extends TrafficPeriod {
  user_id: string;
  username: string;
}

interface History {
  users: User[];
  rows: HistoryRow[];
  /** Whether MAX_USERS left out some users. */
  truncated: boolean;
}

async function loadHistory(userId: string | undefined, signal: AbortSignal): Promise<History> {
  const users = await listUsers(signal);
  const wanted = userId
    ? users.filter(({ id }) => id === userId)
    : [...users].sort((a, b) => b.traffic_used_bytes - a.traffic_used_bytes).slice(0, MAX_USERS);
  const rows: HistoryRow[] = [];
  const queue = [...wanted];
  // Any failure rejects the whole load: a total that silently lacks users would be wrong.
  const worker = async () => {
    for (let user = queue.shift(); user; user = queue.shift()) {
      const { id, username } = user;
      const periods = await getTrafficHistory(id, signal);
      rows.push(...periods.map((period) => ({ ...period, user_id: id, username })));
    }
  };
  await Promise.all(Array.from({ length: CONCURRENCY }, worker));
  return { users, rows, truncated: !userId && users.length > MAX_USERS };
}

interface Month {
  period_ym: string;
  upload_bytes: number;
  download_bytes: number;
  total_bytes: number;
  users: number;
}

/** Sums the rows by month, newest first. */
function byMonth(rows: HistoryRow[]): Month[] {
  const months = new Map<string, Month>();
  for (const row of rows) {
    const month = months.get(row.period_ym) ?? {
      period_ym: row.period_ym,
      upload_bytes: 0,
      download_bytes: 0,
      total_bytes: 0,
      users: 0,
    };
    month.upload_bytes += row.upload_bytes;
    month.download_bytes += row.download_bytes;
    month.total_bytes += row.total_bytes;
    if (row.total_bytes > 0) month.users++;
    months.set(row.period_ym, month);
  }
  return [...months.values()].sort((a, b) => b.period_ym.localeCompare(a.period_ym));
}

export function TrafficHistoryPage() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [userId, setUserId] = useState<string | undefined>(undefined);
  const [resetting, setResetting] = useState(false);
  const fetcher = useCallback((signal: AbortSignal) => loadHistory(userId, signal), [userId]);
  const history = useApi(fetcher);
  // The hook keeps the previous answer while another user loads; do not show it under a new name.
  const rows = (history.data?.rows ?? []).filter((row) => !userId || row.user_id === userId);
  const months = byMonth(rows);

  const reset = async () => {
    setResetting(true);
    try {
      const result = await resetMonthlyTraffic();
      message.success(
        t('Traffic of {month} archived, users: {users}', { month: result.period_ym, users: result.users }),
      );
      history.reload();
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setResetting(false);
    }
  };

  const columns: TableProps<HistoryRow>['columns'] = [
    {
      title: t('Month'),
      dataIndex: 'period_ym',
      sorter: (a, b) => a.period_ym.localeCompare(b.period_ym),
      defaultSortOrder: 'descend',
      filters: months.map(({ period_ym }) => ({ text: period_ym, value: period_ym })),
      onFilter: (value, row) => row.period_ym === value,
    },
    { title: t('User'), dataIndex: 'username', sorter: (a, b) => a.username.localeCompare(b.username) },
    {
      title: t('Upload'),
      dataIndex: 'upload_bytes',
      sorter: (a, b) => a.upload_bytes - b.upload_bytes,
      render: formatBytes,
    },
    {
      title: t('Download'),
      dataIndex: 'download_bytes',
      sorter: (a, b) => a.download_bytes - b.download_bytes,
      render: formatBytes,
    },
    {
      title: t('Total'),
      dataIndex: 'total_bytes',
      sorter: (a, b) => a.total_bytes - b.total_bytes,
      render: formatBytes,
    },
    {
      title: t('Archived'),
      dataIndex: 'archived_at',
      render: (at: string) => new Date(at).toLocaleString(locale),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('traffic history')} error={history.error} onRetry={history.reload} />
      <Card
        title={t('Traffic History')}
        extra={
          <Space wrap>
            <Select
              allowClear
              aria-label={t('User')}
              placeholder={t('All users')}
              value={userId}
              onChange={setUserId}
              options={history.data?.users.map(({ id, username }) => ({ value: id, label: username }))}
              showSearch={{ optionFilterProp: 'label' }}
              style={{ width: 200 }}
            />
            <Button icon={<ReloadOutlined />} loading={history.loading} onClick={history.reload}>
              {t('Reload')}
            </Button>
            <Popconfirm
              title={t('Reset the traffic of all users now?')}
              description={t('The counters are archived under the current month and set to zero. This cannot be undone.')}
              okText={t('Reset')}
              okButtonProps={{ danger: true }}
              disabled={!owner}
              onConfirm={reset}
            >
              <Tooltip title={owner ? undefined : t('Owners only')}>
                <span>
                  <Button danger icon={<UndoOutlined />} disabled={!owner} loading={resetting}>
                    {t('Reset Monthly Traffic')}
                  </Button>
                </span>
              </Tooltip>
            </Popconfirm>
          </Space>
        }
      >
        <Typography.Paragraph type="secondary">
          {t('Months are in UTC. The current month appears once it ends or is reset.')}
        </Typography.Paragraph>
        {history.data?.truncated && (
          <Alert
            type="warning"
            showIcon
            title={t('Only the {max} users with the most traffic are shown. Choose a user to see any other.', {
              max: MAX_USERS,
            })}
          />
        )}
        {history.data && !history.loading && months.length === 0 && (
          <Empty description={t('No archived months yet')} />
        )}
        <Row gutter={[16, 16]}>
          {months.slice(0, MONTH_CARDS).map((month) => (
            <Col key={month.period_ym} xs={24} sm={12} xl={6}>
              <Card size="small" title={month.period_ym}>
                <Statistic title={t('Total')} value={formatBytes(month.total_bytes)} />
                <Typography.Text type="secondary">
                  {t('Upload')}: {formatBytes(month.upload_bytes)}
                  <br />
                  {t('Download')}: {formatBytes(month.download_bytes)}
                  <br />
                  {t('Users with traffic: {count}', { count: month.users })}
                </Typography.Text>
              </Card>
            </Col>
          ))}
        </Row>
      </Card>
      <Card title={t('Monthly traffic by user')}>
        <Table<HistoryRow>
          rowKey={(row) => `${row.user_id}/${row.period_ym}`}
          columns={columns}
          dataSource={rows}
          loading={history.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
