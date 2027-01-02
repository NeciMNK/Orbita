// Overview of the balancers that the panel writes into Xray configs: one on every entry node with
// several exits, and those in the subscriptions of the clients.
//
// Data flow: the cascades decide which nodes have a balancer. The parameters are constants of the
// server (internal/routing/cascade.go, internal/subserver/xray.go); change the table together with
// them.
import { Button, Card, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { listCascades, listNodes } from '../api/client';
import type { Cascade } from '../api/client';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { LoadError } from './LoadError';

interface BalancerRule {
  tag: string;
  place: MessageKey;
  strategy: string;
  observatory: string;
  fallback: MessageKey;
}

const RULES: BalancerRule[] = [
  {
    tag: 'cascade',
    place: 'Entry node of a cascade',
    strategy: 'leastPing',
    observatory: 'observatory: 30s',
    fallback: 'Block the traffic',
  },
  {
    tag: 'Auto_Balancer',
    place: 'Subscription, entry "Auto"',
    strategy: 'leastPing',
    observatory: 'burstObservatory: 3m, sampling 1, timeout 5s',
    fallback: 'A direct connection chosen by weight',
  },
  {
    tag: 'Smart_Auto / Smart_Auto_WL',
    place: 'Subscription, one entry over all servers',
    strategy: 'leastLoad (transit 0, direct 50, relay 100, maxRTT 3s)',
    observatory: 'burstObservatory: 20s, sampling 2, timeout 4s',
    fallback: 'An allowlist relay, else a transit',
  },
  {
    tag: 'Transit_Balancer',
    place: 'Subscription, one entry per transit with a target',
    strategy: 'leastLoad (transit 0, direct 50, maxRTT 3s)',
    observatory: 'burstObservatory: 20s, sampling 2, timeout 4s',
    fallback: 'The transit',
  },
  {
    tag: 'WL_Balancer',
    place: 'Subscription, one entry per relay',
    strategy: 'leastLoad (relay × 100, maxRTT 3s)',
    observatory: 'burstObservatory: 20s, sampling 2, timeout 4s',
    fallback: 'The relay',
  },
];

/** Shows the balancers and their probes read-only; cascades are edited on the routing page. */
export function XrayBalancerOverview() {
  const { t } = useI18n();
  const cascades = useApi(listCascades);
  const nodes = useApi(listNodes);
  const nodeName = (id: string) => nodes.data?.find((node) => node.id === id)?.name ?? id;

  const ruleColumns: TableProps<BalancerRule>['columns'] = [
    { title: t('Balancer'), dataIndex: 'tag', render: (tag: string) => <Typography.Text code>{tag}</Typography.Text> },
    { title: t('Where'), dataIndex: 'place', render: (place: MessageKey) => t(place) },
    { title: t('Strategy'), dataIndex: 'strategy' },
    { title: t('Observatory'), dataIndex: 'observatory' },
    { title: t('If all probes fail'), dataIndex: 'fallback', render: (fallback: MessageKey) => t(fallback) },
  ];

  const cascadeColumns: TableProps<Cascade>['columns'] = [
    { title: t('Cascade'), dataIndex: 'name' },
    { title: t('Entry node'), dataIndex: 'entry_node_id', render: nodeName },
    {
      title: t('Exit nodes'),
      dataIndex: 'exit_node_ids',
      render: (ids: string[]) => (
        <Flex wrap gap={4}>
          {ids.map((id) => (
            <Tag key={id}>{nodeName(id)}</Tag>
          ))}
        </Flex>
      ),
    },
    {
      title: t('Balancer'),
      key: 'balancer',
      // Xray gets a plain rule for a single exit, as there is nothing to choose.
      render: (_, { exit_node_ids }) =>
        exit_node_ids.length > 1 ? <Tag color="success">leastPing</Tag> : <Tag>{t('Not needed for one exit')}</Tag>,
    },
  ];

  return (
    <Flex vertical gap="middle">
      <Card title={t('Balancers and observatory')}>
        <Table<BalancerRule>
          size="small"
          rowKey="tag"
          columns={ruleColumns}
          dataSource={RULES}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      <LoadError what={t('cascades')} error={cascades.error} onRetry={cascades.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <Card
        title={t('Cascades')}
        extra={<Button onClick={() => navigate('routing/cascades')}>{t('Configure')}</Button>}
      >
        <Table<Cascade>
          size="small"
          rowKey="id"
          columns={cascadeColumns}
          dataSource={cascades.data ?? []}
          loading={cascades.loading && !cascades.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
