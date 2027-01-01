// Dashboard: the state of the panel, its machine, the nodes and the users at a glance.
//
// Data flow: telemetry, health and nodes are polled; the rest is loaded once. The server records the
// history of its machine from its start on, so the charts are complete with the first response and
// nothing is collected here. Every source fails on its own, so that one broken endpoint does not
// hide the others.
import { EyeInvisibleOutlined, EyeOutlined } from '@ant-design/icons';
import { Button, Card, Col, Descriptions, Flex, Row, Statistic, Tag, Typography } from 'antd';
import { useState } from 'react';
import type { ReactNode } from 'react';
import { getHealth, getSystemMetrics, listNodes, listProtocols, listUsers } from '../api/client';
import type { MetricSample, SystemMetrics, User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { PRIMARY_COLOR, SECONDARY_COLOR, Sparkline } from '../components/Sparkline';
import type { SparkSeries } from '../components/Sparkline';
import { UpdateActions } from '../components/UpdateActions';
import { formatBitrate, formatBytes, formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { useUpdate } from '../hooks/useUpdate';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';

const HEALTH_POLL_MS = 10_000;
const METRICS_POLL_MS = 5000;
/** From this share on, a resource is highlighted. */
const HIGH_PERCENT = 90;
/** Of a fixed length, as the real one would tell IPv4 from IPv6. */
const MASKED_ADDRESS = '•••.•••.•••.•••';

const FULL_HEIGHT = { height: '100%' };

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

/** Formats a value that the server may not know. */
function known(value: number | null | undefined, format: (value: number) => string = String): string {
  return value == null ? '—' : format(value);
}

interface HistoryChartProps {
  label: string;
  metrics: SystemMetrics;
  /** Values to draw, by their place in a sample. */
  series: { label: string; color: string; pick: (sample: MetricSample) => number | null }[];
  max?: number;
  format: (value: number) => string;
  height?: number;
}

/** Draws values of the history that the server has recorded. */
function HistoryChart({ metrics, series, ...rest }: HistoryChartProps) {
  const lines: SparkSeries[] = series.map(({ pick, ...item }) => ({ ...item, values: metrics.history.map(pick) }));
  return (
    <Sparkline
      {...rest}
      times={metrics.history.map(({ timestamp }) => Date.parse(timestamp))}
      series={lines}
      capacity={metrics.history_capacity}
    />
  );
}

interface ResourceCardProps {
  title: string;
  metrics: SystemMetrics | undefined;
  loading: boolean;
  percent: number | null | undefined;
  pick: (sample: MetricSample) => number | null;
  /** Secondary lines. */
  details: ReactNode[];
}

/** The used share of a resource with its course. */
function ResourceCard({ title, metrics, loading, percent, pick, details }: ResourceCardProps) {
  const { t } = useI18n();
  return (
    <Col xs={24} sm={12} xl={6}>
      <Card size="small" loading={loading} style={FULL_HEIGHT}>
        <Statistic
          title={title}
          valueRender={() => (
            <Flex align="center" gap="small">
              {known(percent, formatPercent)}
              {(percent ?? 0) >= HIGH_PERCENT && <Tag color="error">{t('High')}</Tag>}
            </Flex>
          )}
        />
        {details.map((detail, index) => (
          <Typography.Text key={index} type="secondary" style={{ display: 'block' }}>
            {detail}
          </Typography.Text>
        ))}
        {metrics && (
          <HistoryChart
            label={title}
            metrics={metrics}
            series={[{ label: title, color: PRIMARY_COLOR, pick }]}
            max={100}
            format={formatPercent}
          />
        )}
      </Card>
    </Col>
  );
}

/** The addresses stay hidden until asked for, as dashboards end up in screenshots. */
function ServerAddresses({ addresses }: { addresses: string[] }) {
  const { t } = useI18n();
  const [visible, setVisible] = useState(false);
  return (
    <>
      <Flex justify="space-between" align="center">
        <Typography.Text type="secondary">{t('Server IPs')}</Typography.Text>
        <Button
          type="text"
          size="small"
          icon={visible ? <EyeInvisibleOutlined /> : <EyeOutlined />}
          aria-label={visible ? t('Hide the IP addresses') : t('Show the IP addresses')}
          aria-pressed={visible}
          disabled={addresses.length === 0}
          onClick={() => setVisible(!visible)}
        />
      </Flex>
      {addresses.length === 0 && t('No addresses found')}
      {addresses.map((address) => (
        <div key={address}>
          {visible ? (
            <Typography.Text copyable style={{ wordBreak: 'break-all' }}>
              {address}
            </Typography.Text>
          ) : (
            <Typography.Text>{MASKED_ADDRESS}</Typography.Text>
          )}
        </div>
      ))}
    </>
  );
}

/** Cards about the machine, the panel process and the nodes. */
function Telemetry() {
  const { t, tx } = useI18n();
  const metrics = useApi(getSystemMetrics, METRICS_POLL_MS);
  const health = useApi(getHealth, HEALTH_POLL_MS);
  const nodes = useApi(listNodes, HEALTH_POLL_MS);
  const state = useUpdate();
  const data = metrics.data;
  const update = state.update.data;
  const online = nodes.data?.filter((node) => node.status === 'online').length;
  const healthy = health.error === undefined && health.data?.status === 'ok';
  const waiting = metrics.loading && !data;

  const usage = (used: number | null | undefined, total: number | null | undefined) =>
    t('{used} of {total}', { used: known(used, formatBytes), total: known(total, formatBytes) });
  const averageAndPeak = (average: number | null | undefined, peak: number | null | undefined) =>
    t('Average: {average}, peak: {peak}', { average: known(average, formatPercent), peak: known(peak, formatPercent) });

  return (
    <>
      <LoadError what={t('system metrics')} error={metrics.error} onRetry={metrics.reload} />
      <LoadError what={t('health status')} error={health.error} onRetry={health.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('the update status')} error={state.update.error} onRetry={state.update.reload} />

      <Row gutter={[16, 16]}>
        <ResourceCard
          title={t('CPU')}
          metrics={data}
          loading={waiting}
          percent={data?.host_cpu_pct}
          pick={(sample) => sample.cpu_pct}
          details={[
            `${t('{count} vCPU', { count: known(data?.vcpu_count) })} · ${t('Load average (1 min): {value}', {
              value: known(data?.host_load1, (value) => value.toFixed(2)),
            })}`,
            averageAndPeak(data?.cpu_avg_pct, data?.cpu_peak_pct),
          ]}
        />
        <ResourceCard
          title={t('RAM')}
          metrics={data}
          loading={waiting}
          percent={data?.host_mem_used_pct}
          pick={(sample) => sample.mem_pct}
          details={[
            usage(data?.host_mem_used_bytes, data?.host_mem_total_bytes),
            averageAndPeak(data?.mem_avg_pct, data?.mem_peak_pct),
          ]}
        />
        <ResourceCard
          title={t('Swap')}
          metrics={data}
          loading={waiting}
          percent={data?.swap_used_pct}
          pick={(sample) => sample.swap_pct}
          details={[
            data?.swap_total_bytes === 0 ? t('No swap is set up') : usage(data?.swap_used_bytes, data?.swap_total_bytes),
            averageAndPeak(data?.swap_avg_pct, data?.swap_peak_pct),
          ]}
        />
        <ResourceCard
          title={t('Disk (/)')}
          metrics={data}
          loading={waiting}
          percent={data?.disk_used_pct}
          pick={(sample) => sample.disk_pct}
          details={[
            usage(data?.disk_used_bytes, data?.disk_total_bytes),
            `${t('Free: {value}', { value: known(data?.disk_free_bytes, formatBytes) })} · ${t('Average: {value}', {
              value: known(data?.disk_avg_pct, formatPercent),
            })}`,
          ]}
        />

        <Col xs={24} xl={12}>
          <Card size="small" title={t('Network throughput')} loading={waiting} style={FULL_HEIGHT}>
            {data && (
              <Flex vertical gap="middle">
                <Flex wrap gap="large">
                  <Statistic title={t('Upload (TX)')} valueRender={() => known(data.net_tx_bps, formatBitrate)} />
                  <Statistic title={t('Download (RX)')} valueRender={() => known(data.net_rx_bps, formatBitrate)} />
                </Flex>
                <HistoryChart
                  label={t('Network throughput')}
                  metrics={data}
                  series={[
                    { label: t('Upload (TX)'), color: PRIMARY_COLOR, pick: (sample) => sample.net_tx_bps },
                    { label: t('Download (RX)'), color: SECONDARY_COLOR, pick: (sample) => sample.net_rx_bps },
                  ]}
                  format={formatBitrate}
                  height={120}
                />
                <Descriptions
                  size="small"
                  column={{ xs: 1, sm: 2 }}
                  items={[
                    { key: 'sent', label: t('Total sent'), children: known(data.net_total_tx_bytes, formatBytes) },
                    { key: 'received', label: t('Total received'), children: known(data.net_total_rx_bytes, formatBytes) },
                    { key: 'tx', label: t('Average upload'), children: known(data.net_avg_tx_bps, formatBitrate) },
                    { key: 'rx', label: t('Average download'), children: known(data.net_avg_rx_bps, formatBitrate) },
                    { key: 'peak', label: t('Peak rate'), children: known(data.net_peak_bps, formatBitrate) },
                  ]}
                />
              </Flex>
            )}
          </Card>
        </Col>
        <Col xs={24} xl={12}>
          <Card size="small" title={t('Open connections')} loading={waiting} style={FULL_HEIGHT}>
            {data && (
              <Flex vertical gap="middle">
                <div>
                  <Statistic valueRender={() => known(data.total_sockets)} />
                  <Typography.Text type="secondary">
                    {t('TCP: {tcp}, UDP: {udp}', { tcp: known(data.tcp_sockets), udp: known(data.udp_sockets) })}
                  </Typography.Text>
                </div>
                <HistoryChart
                  label={t('Open connections')}
                  metrics={data}
                  series={[
                    { label: 'TCP', color: PRIMARY_COLOR, pick: (sample) => sample.tcp_sockets },
                    { label: 'UDP', color: SECONDARY_COLOR, pick: (sample) => sample.udp_sockets },
                  ]}
                  format={String}
                  height={120}
                />
              </Flex>
            )}
          </Card>
        </Col>

        <Col xs={24} sm={12} xl={6}>
          <Card size="small" loading={waiting} style={FULL_HEIGHT}>
            <Statistic
              title={t('Panel uptime')}
              valueRender={() => known(data?.uptime_seconds, (seconds) => formatUptime(seconds, t))}
            />
            <Typography.Text type="secondary">
              {t('Operating system: {value}', {
                value: known(data?.host_uptime_seconds, (seconds) => formatUptime(seconds, t)),
              })}
            </Typography.Text>
          </Card>
        </Col>
        <Col xs={24} sm={12} xl={6}>
          <Card size="small" loading={waiting} style={FULL_HEIGHT}>
            <Flex justify="space-between" align="start">
              <Statistic title={t('Panel info')} valueRender={() => data?.version ?? '—'} />
              {(health.data || health.error !== undefined) && (
                <Tag color={healthy ? 'success' : 'error'} style={{ marginInlineEnd: 0 }}>
                  {health.error === undefined ? tx(health.data?.status ?? 'unknown') : t('unreachable')}
                </Tag>
              )}
            </Flex>
            <Typography.Text type="secondary" style={{ display: 'block', marginBottom: 8 }}>
              {t('Go memory')}: {t('{value} MiB', { value: known(data?.mem_alloc_mb) })} · {t('Goroutines')}:{' '}
              {known(data?.goroutines)} · {data?.go_version}
            </Typography.Text>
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
        <Col xs={24} sm={12} xl={6}>
          <Card size="small" loading={waiting} style={FULL_HEIGHT}>
            <ServerAddresses addresses={data?.server_ips ?? []} />
          </Card>
        </Col>
        <Col xs={24} sm={12} xl={6}>
          <Card size="small" loading={nodes.loading && !nodes.data} style={FULL_HEIGHT}>
            <Statistic
              title={t('Online nodes')}
              valueRender={() => (nodes.data ? `${online} / ${nodes.data.length}` : '—')}
            />
          </Card>
        </Col>
      </Row>
    </>
  );
}

export function DashboardPage() {
  const { t } = useI18n();
  const protocols = useApi(listProtocols);
  const users = useApi(listUsers);

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('protocol drivers')} error={protocols.error} onRetry={protocols.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />

      <Telemetry />

      <Row gutter={[16, 16]}>
        <Col xs={24} xl={18}>
          <Card title={t('Users')} loading={users.loading} style={FULL_HEIGHT}>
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
        </Col>
        <Col xs={24} xl={6}>
          <Card title={t('Protocols')} style={FULL_HEIGHT}>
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
