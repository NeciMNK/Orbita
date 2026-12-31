// Overview of the alerts about nodes: thresholds, and which alerts also go to clients.
//
// Data flow: the configuration is loaded once and only shown; it is changed through the API
// (PUT /alerts/config). Squads are loaded for their names alone.
import { Card, Descriptions, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { getAlertConfig, listSquads } from '../api/client';
import type { AlertRoute } from '../api/client';
import { formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { LoadError } from './LoadError';

function Tags({ items }: { items: string[] }) {
  return (
    <Flex wrap gap={4}>
      {items.length === 0 ? '—' : items.map((item) => <Tag key={item}>{item}</Tag>)}
    </Flex>
  );
}

/** Shows the alert configuration read-only. */
export function AlertRoutingCard() {
  const { t } = useI18n();
  const config = useApi(getAlertConfig);
  const squads = useApi(listSquads);
  const threshold = (percent: number) => (percent > 0 ? formatPercent(percent) : t('Off'));
  const seconds = (count: number) => t('{count} s', { count });

  const columns: TableProps<AlertRoute>['columns'] = [
    { title: t('Events'), dataIndex: 'events', render: (events: string[]) => <Tags items={events} /> },
    {
      title: t('Squads'),
      dataIndex: 'squad_ids',
      // Falls back to the ID, so that the route stays readable if the squads failed to load.
      render: (ids: string[]) => (
        <Tags items={ids.map((id) => squads.data?.find((squad) => squad.id === id)?.name ?? id)} />
      ),
    },
    { title: t('Users'), dataIndex: 'user_ids', render: (ids: string[]) => ids.length },
  ];

  return (
    <>
      <LoadError what={t('the alert settings')} error={config.error} onRetry={config.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <Card title={t('Alert routing')} loading={config.loading && !config.data}>
        {config.data && (
          <Flex vertical gap="middle">
            <Descriptions
              size="small"
              column={{ xs: 1, lg: 3 }}
              items={[
                { key: 'cpu', label: t('CPU'), children: threshold(config.data.default.cpu_percent) },
                { key: 'ram', label: t('RAM'), children: threshold(config.data.default.ram_percent) },
                { key: 'hold', label: t('Must last'), children: seconds(config.data.default.hold_seconds) },
                { key: 'speed', label: t('Speed drop'), children: formatPercent(config.data.speed_drop_percent) },
                { key: 'recheck', label: t('Speed recheck after'), children: seconds(config.data.speed_recheck_seconds) },
                {
                  key: 'nodes',
                  label: t('Nodes with their own thresholds'),
                  children: Object.keys(config.data.nodes).length,
                },
              ]}
            />
            <Typography.Text type="secondary">
              {t('Admins get every alert through the Telegram bot. The routes below also send some of them to clients. They are changed through the API: PUT /alerts/config.')}
            </Typography.Text>
            <Table<AlertRoute>
              size="small"
              rowKey={(route) => JSON.stringify(route)}
              columns={columns}
              dataSource={config.data.routes}
              pagination={false}
              scroll={{ x: 'max-content' }}
              locale={{ emptyText: t('No routes: only admins get alerts') }}
            />
          </Flex>
        )}
      </Card>
    </>
  );
}
