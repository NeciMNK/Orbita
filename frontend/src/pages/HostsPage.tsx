// Hosts page: the client-facing endpoints, i.e. what a subscription connects to.
// A direct host is reached on its own node. Clients prefer a permanent transit relay to direct
// hosts. An allowlist relay is the last resort: it only forwards TCP to the inbound of an exit
// node, and moves to a new IP address through DNS.
//
// Data flow: hosts come from /hosts; /nodes only supplies names and options. New hosts
// are created in ConnectionWizardModal, which needs the driver schemas of /protocols.
import { DeleteOutlined, LockOutlined, PlusOutlined, ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Flex, Form, Input, Modal, Popconfirm, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { deleteHost, errorMessage, listHosts, listNodes, listProtocols, swapRelayIP, updateHostAccess } from '../api/client';
import type { Host, InboundInfo } from '../api/client';
import { AccessPolicyModal, AccessTag } from '../components/AccessPolicyModal';
import { ConnectionWizardModal } from '../components/ConnectionWizardModal';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, canWriteNodes, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { isIPv4, textRule } from '../validation';

interface SwapRelayModalProps {
  host: Host;
  onClose: () => void;
}

function SwapRelayModal({ host, onClose }: SwapRelayModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<{ new_ip: string }>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: { new_ip: string }) => {
    setSaving(true);
    try {
      await swapRelayIP(host.id, values);
      message.success(t('{domain} now points to {ip}', { domain: host.domain, ip: values.new_ip }));
      onClose();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Swap relay IP of {name}', { name: host.name })}
      okText={t('Update DNS')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Flex vertical gap="middle">
        <Alert
          type="warning"
          showIcon
          title={t('This changes the public A record of {domain}', { domain: host.domain })}
          description={t('Set up the relay on the new server first. Clients follow once their DNS cache expires (TTL 60 seconds) and keep their subscription.')}
        />
        <Form form={form} layout="vertical" onFinish={(values) => void submit(values)}>
          <Form.Item
            name="new_ip"
            label={t('New IP address')}
            extra={t('Public IPv4 address')}
            rules={[
              { required: true, message: t('The new IP address is required') },
              textRule(isIPv4, t('Enter an IPv4 address')),
            ]}
            normalize={(value: string) => value.trim()}
          >
            <Input autoFocus autoComplete="off" />
          </Form.Item>
        </Form>
      </Flex>
    </Modal>
  );
}

/** Marks an inbound with post-quantum protection; the tooltip tells which. */
function PostQuantumTag({ inbound }: { inbound: InboundInfo }) {
  const { t } = useI18n();
  const parts = [
    inbound.pq_encryption && t('VLESS encryption (ML-KEM-768)'),
    inbound.pq_signature && t('Reality signature (ML-DSA-65)'),
  ].filter(Boolean);
  if (parts.length === 0) return null;
  return (
    <Tooltip title={`${t('Post-quantum encryption')}: ${parts.join(', ')}`}>
      <Tag color="cyan">PQ</Tag>
    </Tooltip>
  );
}

/** Marks an inbound whose traffic relies on a reverse proxy or the protocol itself for encryption. */
function PlainTag({ inbound }: { inbound: InboundInfo }) {
  const { t } = useI18n();
  // The other protocols without TLS have no such choice, so a mark would tell nothing.
  if (inbound.security !== 'none' || !['vless', 'vmess', 'trojan'].includes(inbound.protocol)) return null;
  return (
    <Tooltip title={t('The connection has no TLS')}>
      <Tag color="orange">{t('No TLS')}</Tag>
    </Tooltip>
  );
}

/** Shows the role of a connection; the tooltip tells when clients use it. */
function RoleTag({ host }: { host: Host }) {
  const { t } = useI18n();
  if (host.is_transit_relay) {
    return (
      <Tooltip title={t('Always used first while it is reachable')}>
        <Tag color="blue">{t('Transit')}</Tag>
      </Tooltip>
    );
  }
  if (host.is_whitelist_relay) {
    return (
      <Tooltip title={t('Used only when direct and transit servers are blocked')}>
        <Tag color="purple">{t('Allowlist bypass')}</Tag>
      </Tooltip>
    );
  }
  return (
    <Tooltip title={t('An ordinary server that clients reach directly. Also the fallback for transit.')}>
      <Tag color="green">{t('Direct')}</Tag>
    </Tooltip>
  );
}

/** Explains why the IP of a relay cannot be swapped, or returns undefined if it can. */
function swapObstacle(host: Host, writable: boolean): MessageKey | undefined {
  if (!writable) return 'Your role does not permit changes';
  if (!host.is_whitelist_relay) return 'Only for allowlist relays';
  if (!host.dns_zone_id) return 'This relay has no DNS zone';
  return undefined;
}

export function HostsPage() {
  const { t } = useI18n();
  const { message } = App.useApp();
  const hosts = useApi(listHosts);
  const nodes = useApi(listNodes);
  const protocols = useApi(listProtocols);
  const session = useSession();
  const writable = canWriteNodes(session);
  const [adding, setAdding] = useState(false);
  const [accessHost, setAccessHost] = useState<Host | null>(null);
  const [swapping, setSwapping] = useState<Host | null>(null);

  // Fall back to the ID, so that a deleted node or a failed request stays visible.
  const nodeName = (id: string) => nodes.data?.find((node) => node.id === id)?.name ?? id;
  const hostName = (id: string) => hosts.data?.find((host) => host.id === id)?.name ?? id;

  const removeHost = async (host: Host) => {
    try {
      await deleteHost(host.id);
      message.success(t('Deleted {name}', { name: host.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted the host already.
    hosts.reload();
  };

  const columns: TableProps<Host>['columns'] = [
    { title: t('Name'), dataIndex: 'name', sorter: (a, b) => a.name.localeCompare(b.name) },
    { title: t('Domain'), dataIndex: 'domain' },
    { title: t('Port'), dataIndex: 'port' },
    { title: t('Weight'), dataIndex: 'weight', sorter: (a, b) => a.weight - b.weight },
    {
      title: t('Type'),
      key: 'role',
      render: (_, host) => <RoleTag host={host} />,
    },
    {
      title: t('Relay links'),
      key: 'links',
      render: (_, host) =>
        host.is_transit_relay ? (
          <Flex vertical>
            <span>{t('Relay: {name}', { name: host.relay_node_id ? nodeName(host.relay_node_id) : '—' })}</span>
            <span>{t('Target: {name}', { name: host.decoy_host_id ? hostName(host.decoy_host_id) : '—' })}</span>
          </Flex>
        ) : host.is_whitelist_relay ? (
          <Flex vertical>
            <span>{t('Relay: {name}', { name: host.relay_node_id ? nodeName(host.relay_node_id) : '—' })}</span>
            <span>{t('Main direct server: {name}', { name: host.decoy_host_id ? hostName(host.decoy_host_id) : t('automatic') })}</span>
            {host.standby_domains.length > 0 && (
              <span>{t('Standby: {domains}', { domains: host.standby_domains.join(', ') })}</span>
            )}
          </Flex>
        ) : (
          '—'
        ),
    },
    {
      title: t('Inbound'),
      key: 'inbound',
      render: (_, { inbound }) => (
        <Flex vertical>
          {inbound.node_id ? t('{tag} on {node}', { tag: inbound.tag, node: nodeName(inbound.node_id) }) : inbound.tag}
          <Space size={4}>
            <Typography.Text type="secondary">
              {inbound.protocol} / {inbound.network} / {inbound.security}
            </Typography.Text>
            <PostQuantumTag inbound={inbound} />
            <PlainTag inbound={inbound} />
          </Space>
        </Flex>
      ),
    },
    { title: t('Access'), key: 'access', render: (_, host) => <AccessTag policy={host.access_policy} /> },
    {
      title: t('Status'),
      dataIndex: 'enabled',
      render: (enabled: boolean) => (
        <Tag color={enabled ? 'success' : 'default'}>{enabled ? t('Enabled') : t('Disabled')}</Tag>
      ),
    },
    {
      title: '',
      key: 'actions',
      render: (_, host) => {
        const obstacle = swapObstacle(host, canWrite(session)); // not for admins with a node limit
        return (
          <Space>
            <Button size="small" icon={<LockOutlined />} disabled={!writable} onClick={() => setAccessHost(host)}>
              {t('Access')}
            </Button>
            <Tooltip title={obstacle && t(obstacle)}>
              {/* A disabled button fires no mouse events; the span keeps the tooltip working. */}
              <span>
                <Button
                  size="small"
                  icon={<SwapOutlined />}
                  disabled={obstacle !== undefined}
                  onClick={() => setSwapping(host)}
                >
                  {t('Swap relay IP')}
                </Button>
              </span>
            </Tooltip>
            <Popconfirm
              title={t('Delete {name}?', { name: host.name })}
              description={t('It disappears from all subscriptions. Relays using it as decoy switch to automatic selection.')}
              okText={t('Delete')}
              okButtonProps={{ danger: true }}
              disabled={!writable}
              onConfirm={() => removeHost(host)}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={!writable}
                aria-label={t('Delete {name}', { name: host.name })}
              />
            </Popconfirm>
          </Space>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('hosts')} error={hosts.error} onRetry={hosts.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('protocol drivers')} error={protocols.error} onRetry={protocols.reload} />
      <Card
        title={t('Hosts & Inbounds')}
        extra={
          <Space>
            <Button
              icon={<ReloadOutlined />}
              loading={hosts.loading}
              onClick={() => {
                hosts.reload();
                nodes.reload();
              }}
            >
              {t('Reload')}
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              // The form takes its initial values from the driver schemas, so it must
              // not open before they have arrived.
              disabled={!writable || !protocols.data?.length}
              onClick={() => setAdding(true)}
            >
              {t('Create connection')}
            </Button>
          </Space>
        }
      >
        <Table<Host>
          rowKey="id"
          columns={columns}
          dataSource={hosts.data ?? []}
          loading={hosts.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {adding && (
        <ConnectionWizardModal
          hosts={hosts.data ?? []}
          nodes={nodes.data ?? []}
          drivers={protocols.data ?? []}
          onClose={() => setAdding(false)}
          onCreated={() => {
            setAdding(false);
            hosts.reload();
          }}
        />
      )}
      {accessHost && (
        <AccessPolicyModal
          name={accessHost.name}
          policy={accessHost.access_policy}
          save={(policy) => updateHostAccess(accessHost.id, policy)}
          onClose={() => setAccessHost(null)}
          onSaved={() => {
            setAccessHost(null);
            hosts.reload();
          }}
        />
      )}
      {swapping && <SwapRelayModal host={swapping} onClose={() => setSwapping(null)} />}
    </Flex>
  );
}
