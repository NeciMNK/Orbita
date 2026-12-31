import { Card, Col, Descriptions, Flex, Row, Statistic, Tag } from 'antd';
import { getHealth, listProtocols, listUsers } from '../api/client';
import type { User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';

const HEALTH_POLL_MS = 10_000;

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
                { key: 'version', label: t('Version'), children: health.data?.version ?? '—' },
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
    </Flex>
  );
}
