// Dashboard: the state of the panel, its machine, the nodes and the users at a glance.
//
// Data flow: telemetry, health and nodes are polled; the rest is loaded once. The latest samples of
// the telemetry are kept here for the charts, as the server stores no history. Every source fails on
// its own, so that one broken endpoint does not hide the others.
import { Button, Card, Col, Descriptions, Flex, Row, Statistic, Tag, Typography } from 'antd';
import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { getHealth, getSystemMetrics, listNodes, listProtocols, listUsers } from '../api/client';
import type { SystemMetrics, User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { Sparkline } from '../components/Sparkline';
import type { SparkPoint } from '../components/Sparkline';
import { UpdateActions } from '../components/UpdateActions';
import { formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { useUpdate } from '../hooks/useUpdate';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';

const HEALTH_POLL_MS = 10_000;
const METRICS_POLL_MS = 5000;
/** Length of the charts: 30 samples are about two and a half minutes. */
const MAX_SAMPLES = 30;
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

interface Sample {
  at: number;
  metrics: SystemMetrics;
}

/** Collects the latest responses. The buffer starts empty whenever the dashboard is opened. */
function useSamples(metrics: SystemMetrics | undefined): Sample[] {
  const [samples, setSamples] = useState<Sample[]>([]);
  useEffect(() => {
    // Every response is a new object, so equal values in a row are recorded as well.
    if (metrics) setSamples((old) => [...old, { at: Date.now(), metrics }].slice(-MAX_SAMPLES));
  }, [metrics]);
  return samples;
}

interface TileProps {
  title: string;
  value: ReactNode;
  loading: boolean;
  /** Secondary line. */
  children?: ReactNode;
}

function Tile({ title, value, loading, children }: TileProps) {
  return (
    <Col xs={24} sm={12} xl={6}>
      <Card size="small" loading={loading} style={{ height: '100%' }}>
        <Statistic title={title} valueRender={() => value} />
        {children && <Typography.Text type="secondary">{children}</Typography.Text>}
      </Card>
    </Col>
  );
}

interface ChartTileProps {
  title: string;
  points: SparkPoint[];
  max?: number;
  format: (value: number) => string;
  /** Whether the current value deserves attention. */
  high: boolean;
  loading: boolean;
  /** Secondary line. */
  children: ReactNode;
}

/** A current value with its course over the latest samples. */
function ChartTile({ title, points, max, format, high, loading, children }: ChartTileProps) {
  const { t } = useI18n();
  const current = points.at(-1)?.value ?? null;
  return (
    <Col xs={24} lg={12}>
      <Card size="small" loading={loading} style={{ height: '100%' }}>
        <Statistic
          title={title}
          valueRender={() => (
            <Flex align="center" gap="small">
              {current === null ? '—' : format(current)}
              {high && <Tag color="error">{t('High')}</Tag>}
            </Flex>
          )}
        />
        <Typography.Text type="secondary">{children}</Typography.Text>
        <Sparkline label={title} points={points} capacity={MAX_SAMPLES} max={max} format={format} />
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
  const online = nodes.data?.filter((node) => node.status === 'online').length;
  const waiting = metrics.loading && !data;
  const samples = useSamples(data);
  const series = (pick: (metrics: SystemMetrics) => number | null): SparkPoint[] =>
    samples.map(({ at, metrics: sample }) => ({ at, value: pick(sample) }));
  // Some systems provide the load but no CPU usage. The first CPU value is null everywhere, so one
  // sample proves nothing. Both never share a chart, because their scales differ.
  const onlyLoad =
    samples.length > 1 && samples.every(({ metrics: sample }) => sample.host_cpu_pct === null) && data?.host_load1 != null;
  const load = data?.host_load1?.toFixed(2) ?? '—';

  return (
    <>
      <LoadError what={t('system metrics')} error={metrics.error} onRetry={metrics.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('the update status')} error={state.update.error} onRetry={state.update.reload} />
      <Row gutter={[16, 16]}>
        {onlyLoad ? (
          <ChartTile
            title={t('Load average (1 min)')}
            points={series((sample) => sample.host_load1)}
            format={(value) => value.toFixed(2)}
            high={false}
            loading={waiting}
          >
            {t('The system does not report the CPU usage')}
          </ChartTile>
        ) : (
          <ChartTile
            title={t('CPU')}
            points={series((sample) => sample.host_cpu_pct)}
            max={100}
            format={formatPercent}
            high={(data?.host_cpu_pct ?? 0) >= HIGH_PERCENT}
            loading={waiting}
          >
            {t('Load average (1 min): {value}', { value: load })}
          </ChartTile>
        )}
        <ChartTile
          title={t('RAM')}
          points={series((sample) => sample.host_mem_used_pct)}
          max={100}
          format={formatPercent}
          high={(data?.host_mem_used_pct ?? 0) >= HIGH_PERCENT}
          loading={waiting}
        >
          {t('Panel process: {value} MiB', { value: data?.mem_alloc_mb ?? '—' })}
        </ChartTile>
        <Tile title={t('Uptime')} value={data ? formatUptime(data.uptime_seconds, t) : '—'} loading={waiting}>
          {data && `${data.go_version}, ${t('goroutines: {count}', { count: data.goroutines })}`}
        </Tile>
        <Tile
          title={t('Online nodes')}
          value={nodes.data ? `${online} / ${nodes.data.length}` : '—'}
          loading={nodes.loading && !nodes.data}
        />
        <Col xs={24} xl={12}>
          <Card size="small" loading={waiting} style={{ height: '100%' }}>
            <Statistic title={t('Panel version')} valueRender={() => data?.version ?? '—'} />
            <Flex wrap align="center" gap="small">
              {update?.update_available && (
                <Button size="small" type="link" style={{ paddingInline: 0 }} onClick={() => navigate('settings/panel')}>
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
