import { Card, Col, Descriptions, Flex, Row, Statistic, Tag } from 'antd';
import { getHealth, listProtocols, listUsers } from '../api/client';
import type { User } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';

const HEALTH_POLL_MS = 10_000;

function summarize(users: User[]) {
  const count = (test: (user: User) => boolean) => users.filter(test).length;
  return [
    { title: 'Total users', value: users.length },
    { title: 'Active', value: count((user) => user.status === 'active') },
    { title: 'Expired', value: count((user) => user.status === 'expired') },
    { title: 'Limited', value: count((user) => user.status === 'limited') },
    { title: 'Disabled', value: count((user) => user.status === 'disabled') },
    { title: 'Never expire', value: count((user) => !user.expire_at) },
  ];
}

export function DashboardPage() {
  const health = useApi(getHealth, HEALTH_POLL_MS);
  const protocols = useApi(listProtocols);
  const users = useApi(listUsers);

  const healthy = health.error === undefined && health.data?.status === 'ok';

  return (
    <Flex vertical gap="middle">
      <LoadError what="health status" error={health.error} onRetry={health.reload} />
      <LoadError what="protocol drivers" error={protocols.error} onRetry={protocols.reload} />
      <LoadError what="users" error={users.error} onRetry={users.reload} />

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={16}>
          <Card title="Panel health" loading={health.loading && !health.data} style={{ height: '100%' }}>
            <Descriptions
              column={1}
              items={[
                {
                  key: 'status',
                  label: 'Status',
                  children: (
                    <Tag color={healthy ? 'success' : 'error'}>
                      {health.error === undefined ? (health.data?.status ?? 'unknown') : 'unreachable'}
                    </Tag>
                  ),
                },
                { key: 'service', label: 'Service', children: health.data?.service ?? '—' },
                { key: 'version', label: 'Version', children: health.data?.version ?? '—' },
              ]}
            />
          </Card>
        </Col>
        <Col xs={24} lg={8}>
          <Card title="Protocols" style={{ height: '100%' }}>
            <Statistic
              title="Registered drivers"
              value={protocols.data?.length ?? '—'}
              loading={protocols.loading}
            />
          </Card>
        </Col>
      </Row>

      <Card title="Users" loading={users.loading}>
        {users.data && (
          <Row gutter={[16, 16]}>
            {summarize(users.data).map((item) => (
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
