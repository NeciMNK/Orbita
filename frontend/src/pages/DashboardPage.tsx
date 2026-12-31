// Dashboard: the state of the panel, its machine, the nodes and the users at a glance.
//
// Data flow: telemetry, health and nodes are polled; the rest is loaded once. Every source fails on
// its own, so that one broken endpoint does not hide the others.
import { Button, Card, Col, Descriptions, Flex, Progress, Row, Statistic, Tag, Typography } from 'antd';
import type { ReactNode } from 'react';
import { getHealth, getSystemMetrics, listNodes, listProtocols, listUsers } from '../api/client';
import type { User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { UpdateActions } from '../components/UpdateActions';
import { formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { useUpdate } from '../hooks/useUpdate';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';

const HEALTH_POLL_MS = 10_000;
const METRICS_POLL_MS = 5000;
/** From this share on, CPU and memory are highlighted. */
const HIGH_PERCENT = 90;

function summarize(users: User[], t: Translate) {
  const count = (test: (user: User) => boolean) => users.filter(test).length;
  return [
    { title: t('Total users'), value: users.length },
    { title: t('Active'), value: count((user) => user.status === 'active') },
    { title: t('Expired'), value: count((user) => user.status === 'expired') },
    { title: t('Limited'), value: count((user) => user.status === 'limited') },
    { title: t('Disabled'), value: count((user) => user.status === 'disabled') },
    { title: t('Never expire'), value: count((user) => !user.expire_at) },
  ];
}

function formatUptime(seconds: number, t: Translate): string {
  const minutes = Math.floor(seconds / 60);
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t('{hours}h {minutes}m', { hours, minutes: minutes % 60 });
  return t('{days}d {hours}h', { days: Math.floor(hours / 24), hours: hours % 24 });
}

interface TileProps {
  title: string;
  value: ReactNode;
  /** Adds a bar; null or absent if there is nothing to measure. */
  percent?: number | null;
  loading: boolean;
  /** Secondary line. */
  children?: ReactNode;
}

function Tile({ title, value, percent, loading, children }: TileProps) {
  return (
    <Col xs={24} sm={12} xl={8} xxl={4}>
      <Card size="small" loading={loading} style={{ height: '100%' }}>
        <Statistic title={title} valueRender={() => value} />
        {typeof percent === 'number' && (
          <Progress
            aria-label={title}
            percent={percent}
            showInfo={false}
            size="small"
            status={percent >= HIGH_PERCENT ? 'exception' : 'normal'}
          />
        )}
        {children && <Typography.Text type="secondary">{children}</Typography.Text>}
      </Card>
    </Col>
  );
}

/** Tiles about the panel process, its machine and the nodes. */
function Telemetry() {
  const { t } = useI18n();
  const metrics = useApi(getSystemMetrics, METRICS_POLL_MS);
  const nodes = useApi(listNodes, HEALTH_POLL_MS);
  const state = useUpdate();
  const data = metrics.data;
  const update = state.update.data;
  const percentOrDash = (value: number | null | undefined) => (typeof value === 'number' ? formatPercent(value) : '—');
  const online = nodes.data?.filter((node) => node.status === 'online').length;
  const waiting = metrics.loading && !data;

  return (
    <>
      <LoadError what={t('system metrics')} error={metrics.error} onRetry={metrics.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('the update status')} error={state.update.error} onRetry={state.update.reload} />
      <Row gutter={[16, 16]}>
        <Tile title={t('CPU')} value={percentOrDash(data?.host_cpu_pct)} percent={data?.host_cpu_pct} loading={waiting}>
          {t('Load average (1 min): {value}', { value: data?.host_load1?.toFixed(2) ?? '—' })}
        </Tile>
        <Tile title={t('RAM')} value={percentOrDash(data?.host_mem_used_pct)} percent={data?.host_mem_used_pct} loading={waiting}>
          {t('Panel process: {value} MiB', { value: data?.mem_alloc_mb ?? '—' })}
        </Tile>
        <Tile title={t('Uptime')} value={data ? formatUptime(data.uptime_seconds, t) : '—'} loading={waiting}>
          {data && `${data.go_version}, ${t('goroutines: {count}', { count: data.goroutines })}`}
        </Tile>
        <Tile
          title={t('Online nodes')}
          value={nodes.data ? `${online} / ${nodes.data.length}` : '—'}
          loading={nodes.loading && !nodes.data}
        />
        <Col xs={24} xl={16} xxl={8}>
          <Card size="small" loading={waiting} style={{ height: '100%' }}>
            <Statistic title={t('Panel version')} valueRender={() => data?.version ?? '—'} />
            <Flex wrap align="center" gap="small">
              {update?.update_available && (
                <Button size="small" type="link" style={{ paddingInline: 0 }} onClick={() => navigate('settings/updates')}>
                  <Tag color="warning" style={{ cursor: 'pointer' }}>
                    {update.restart_required
                      ? t('Restart required')
                      : t('Update {version} is available', { version: update.latest_version })}
                  </Tag>
                </Button>
              )}
              {update?.latest_version && !update.update_available && <Tag color="success">{t('Up to date')}</Tag>}
              <UpdateActions state={state} size="small" />
            </Flex>
          </Card>
        </Col>
      </Row>
    </>
  );
}

export function DashboardPage() {
  const { t, tx } = useI18n();
  const health = useApi(getHealth, HEALTH_POLL_MS);
  const protocols = useApi(listProtocols);
  const users = useApi(listUsers);

  const healthy = health.error === undefined && health.data?.status === 'ok';

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('health status')} error={health.error} onRetry={health.reload} />
      <LoadError what={t('protocol drivers')} error={protocols.error} onRetry={protocols.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />

      <Telemetry />

      <Card title={t('Users')} loading={users.loading}>
        {users.data && (
          <Row gutter={[16, 16]}>
            {summarize(users.data, t).map((item) => (
              <Col key={item.title} xs={12} md={8} xl={4}>
                <Statistic title={item.title} value={item.value} />
              </Col>
            ))}
          </Row>
        )}
      </Card>

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={16}>
          <Card title={t('Panel health')} loading={health.loading && !health.data} style={{ height: '100%' }}>
            <Descriptions
              column={1}
              items={[
                {
                  key: 'status',
                  label: t('Status'),
                  children: (
                    <Tag color={healthy ? 'success' : 'error'}>
                      {health.error === undefined ? tx(health.data?.status ?? 'unknown') : t('unreachable')}
                    </Tag>
                  ),
                },
                { key: 'service', label: t('Service'), children: health.data?.service ?? '—' },
              ]}
            />
          </Card>
        </Col>
        <Col xs={24} lg={8}>
          <Card title={t('Protocols')} style={{ height: '100%' }}>
            <Statistic
              title={t('Registered drivers')}
              value={protocols.data?.length ?? '—'}
              loading={protocols.loading}
            />
          </Card>
        </Col>
      </Row>
    </Flex>
  );
}
