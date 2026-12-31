// Overview of how users are spread and moved between servers: automatic selection, failover of the
// allowlist relays with their live probe results, and the sticky choice of an exit.
//
// Data flow: the probe results are polled, the hosts supply the names. The timings are constants of
// the server (internal/subserver/xray.go, internal/wlrelay/health.go, internal/routing/sticky.go);
// change the texts together with them.
import { Alert, Card, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { listHostHealth, listHosts } from '../api/client';
import type { HostHealth } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { LoadError } from './LoadError';

const POLL_MS = 10_000;

/** Shows the balancers read-only; hosts and weights are edited on the page of the hosts. */
export function BalancersOverview() {
  const { t, locale } = useI18n();
  const hosts = useApi(listHosts);
  const health = useApi(listHostHealth, POLL_MS);

  const columns: TableProps<HostHealth>['columns'] = [
    {
      title: t('Relay'),
      dataIndex: 'host_id',
      render: (id: string) => hosts.data?.find((host) => host.id === id)?.name ?? id,
    },
    {
      title: t('Probed from'),
      dataIndex: 'probe_vantage',
      render: (vantage: HostHealth['probe_vantage']) => (vantage === 'master' ? t('Master') : t('Region')),
    },
    {
      title: t('Health'),
      dataIndex: 'is_healthy',
      render: (healthy: boolean, { last_error }) => (
        <Flex vertical gap={4} style={{ maxWidth: 360 }}>
          <span>
            <Tag color={healthy ? 'success' : 'error'}>{healthy ? t('Healthy') : t('Unavailable')}</Tag>
          </span>
          {last_error && (
            <Typography.Text type="danger" style={{ whiteSpace: 'normal' }}>
              {last_error}
            </Typography.Text>
          )}
        </Flex>
      ),
    },
    {
      title: t('Latency'),
      dataIndex: 'last_rtt_ms',
      render: (ms: number | null) => (ms === null ? '—' : t('{ms} ms', { ms })),
    },
    {
      title: t('In subscriptions'),
      dataIndex: 'in_service',
      render: (inService: boolean, { kept_by_breaker }) =>
        kept_by_breaker ? <Tag color="warning">{t('Kept as the last relay')}</Tag> : inService ? t('yes') : t('no'),
    },
    {
      title: t('Last checked'),
      dataIndex: 'checked_at',
      render: (at: string) => new Date(at).toLocaleString(locale),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <Card title={t('Automatic selection')}>
        <Typography.Paragraph style={{ marginBottom: 0 }}>
          {t('The entry "Auto" of a subscription contains all direct connections. The app measures them every 3 minutes and uses the fastest one. Until the first result, the server chooses at random according to the weight of the connection and the load of its node.')}
        </Typography.Paragraph>
      </Card>
      <LoadError what={t('hosts')} error={hosts.error} onRetry={hosts.reload} />
      <LoadError what={t('the relay health')} error={health.error} onRetry={health.reload} />
      <Card title={t('Allowlist relay failover')}>
        <Typography.Paragraph type="secondary">
          {t('Apps move to the relay when the direct connection stops answering, usually within 20 seconds, and return by themselves. The panel takes a relay out of subscriptions after 3 failed probes in a row and puts it back after 2 successful ones, but never removes the last one.')}
        </Typography.Paragraph>
        <Table<HostHealth>
          size="small"
          rowKey={({ host_id, probe_vantage }) => `${host_id}/${probe_vantage}`}
          columns={columns}
          dataSource={health.data ?? []}
          loading={health.loading && !health.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
          locale={{ emptyText: t('No probe results: there are no enabled relays, or probing is not configured') }}
        />
      </Card>
      <Card title={t('Sticky sessions')}>
        <Flex vertical gap="middle">
          <Typography.Text>
            {t('A user who chooses a country keeps the same exit until 15 minutes after the last activity, because websites end sessions when the address changes.')}
          </Typography.Text>
          <Alert
            type="info"
            showIcon
            title={t('Not in use yet')}
            description={t('The rule exists in the panel, but user traffic does not pass through it so far. To keep a user on one exit now, pin the exit on the routing page.')}
          />
        </Flex>
      </Card>
    </Flex>
  );
}
