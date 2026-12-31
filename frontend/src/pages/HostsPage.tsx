// Hosts page: the client-facing endpoints, i.e. what a subscription connects to.
// A direct host is reached on its own node. An allowlist relay only forwards TCP to
// the inbound of an exit node, and moves to a new IP address through DNS.
//
// Data flow: hosts come from /hosts; /nodes only supplies names and options. The
// inbound form is generated from the driver schemas of /protocols, so the page
// knows no protocol itself.
import { DeleteOutlined, PlusOutlined, ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Divider,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Row,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createHost,
  deleteHost,
  errorMessage,
  listHosts,
  listNodes,
  listProtocols,
  swapRelayIP,
} from '../api/client';
import type { ClusterNode, Host, ProtocolDriverInfo } from '../api/client';
import { LoadError } from '../components/LoadError';
import { SchemaProperties } from '../components/SchemaField';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { compactValue, isRecord, requiredDefaults } from '../schema/jsonSchema';
import { isFQDN, isIPAddress, isIPv4, nameRules, textRule } from '../validation';

// Limits enforced by the API.
const MAX_PORT = 65_535;
const MAX_WEIGHT = 10_000;
const DEFAULT_WEIGHT = 100;
const MAX_STANDBY_DOMAINS = 10;

const dnsRefRule = {
  pattern: /^[A-Za-z0-9._-]{0,128}$/,
  message: 'Use at most 128 letters, digits, ".", "_" and "-"',
};

interface HostForm {
  name: string;
  domain: string;
  port: number;
  weight: number;
  enabled: boolean;
  is_whitelist_relay: boolean;
  // Rendered for relays only, hence undefined for direct hosts.
  relay_node_id?: string;
  decoy_host_id?: string;
  dns_provider?: string;
  dns_zone_id?: string;
  dns_record_id?: string;
  standby_domains?: string[];
  protocol: string;
  inbound_node_id?: string;
  /** Driver settings, shaped by the schema of the selected protocol. */
  inbound?: Record<string, unknown>;
}

interface AddHostModalProps {
  hosts: Host[];
  nodes: ClusterNode[];
  drivers: ProtocolDriverInfo[];
  onClose: () => void;
  onCreated: () => void;
}

function AddHostModal({ hosts, nodes, drivers, onClose, onCreated }: AddHostModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<HostForm>();
  const [saving, setSaving] = useState(false);
  const isRelay = Form.useWatch('is_whitelist_relay', form) ?? false;
  const protocol = Form.useWatch('protocol', form) ?? drivers[0]?.id;
  const inbound: unknown = Form.useWatch('inbound', form);
  const schema = drivers.find((driver) => driver.id === protocol)?.settings_schema;

  const nodeOptions = nodes.map((node) => ({ value: node.id, label: node.name }));
  // The API refuses a relay as decoy: it would send ordinary traffic through a relay.
  const decoyOptions = hosts
    .filter((host) => !host.is_whitelist_relay)
    .map((host) => ({ value: host.id, label: `${host.name} (${host.domain})` }));

  const submit = async (values: HostForm) => {
    const settings = compactValue(values.inbound);
    setSaving(true);
    try {
      const host = await createHost({
        name: values.name,
        domain: values.domain,
        port: values.port,
        weight: values.weight,
        enabled: values.enabled,
        is_whitelist_relay: values.is_whitelist_relay,
        relay_node_id: values.relay_node_id ?? null,
        decoy_host_id: values.decoy_host_id ?? null,
        dns_provider: values.dns_provider ?? '',
        dns_zone_id: values.dns_zone_id ?? '',
        dns_record_id: values.dns_record_id ?? '',
        standby_domains: values.standby_domains ?? [],
        inbound: {
          ...(isRecord(settings) ? settings : {}),
          protocol: values.protocol,
          node_id: values.inbound_node_id,
        },
      });
      message.success(`Created ${host.name}`);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Add host"
      okText="Create"
      width={760}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      // A stray click must not discard a long form.
      maskClosable={false}
    >
      <Form<HostForm>
        form={form}
        layout="vertical"
        scrollToFirstError
        initialValues={{
          port: 443,
          weight: DEFAULT_WEIGHT,
          enabled: true,
          is_whitelist_relay: false,
          protocol: drivers[0]?.id,
          inbound: schema && requiredDefaults(schema, schema),
        }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label="Name" extra="Shown to users" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="is_whitelist_relay"
          label="Allowlist relay"
          valuePropName="checked"
          extra="A relay forwards TCP to an exit node and is used when direct hosts are unreachable"
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="domain"
          label="Domain"
          // Check again after toggling the relay switch, which changes the rule.
          dependencies={['is_whitelist_relay']}
          extra={
            isRelay
              ? 'Must be a domain name, never an IPv4 or IPv6 address: a blocked relay is replaced by a DNS update'
              : 'Domain name (recommended) or IP address'
          }
          rules={[
            { required: true, message: 'Domain is required' },
            isRelay
              ? textRule(isFQDN, 'Enter a full domain name such as relay.example.com, not an IP address')
              : textRule(
                  (text) => isFQDN(text) || isIPAddress(text),
                  'Enter a full domain name or an IP address',
                ),
          ]}
          normalize={(value: string) => value.trim()}
        >
          <Input autoComplete="off" placeholder={isRelay ? 'relay.example.com' : 'host.example.com'} />
        </Form.Item>
        <Row gutter={16}>
          <Col xs={24} sm={8}>
            <Form.Item
              name="port"
              label="Port"
              rules={[{ required: true, message: 'Port is required' }]}
            >
              <InputNumber min={1} max={MAX_PORT} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={8}>
            <Form.Item
              name="weight"
              label="Weight"
              tooltip="A higher weight attracts more users"
              rules={[{ required: true, message: 'Weight is required' }]}
            >
              <InputNumber min={1} max={MAX_WEIGHT} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={8}>
            <Form.Item name="enabled" label="Enabled" valuePropName="checked">
              <Switch />
            </Form.Item>
          </Col>
        </Row>

        {/* The API refuses these fields for direct hosts. Unmounting them also takes
            them out of the submitted values. */}
        {isRelay && (
          <>
            <Divider titlePlacement="start">Relay</Divider>
            <Form.Item
              name="relay_node_id"
              label="Relay node"
              rules={[{ required: true, message: 'A relay needs a relay node' }]}
            >
              <Select options={nodeOptions} showSearch={{ optionFilterProp: 'label' }} />
            </Form.Item>
            <Form.Item
              name="decoy_host_id"
              label="Decoy host"
              extra="Direct host that carries traffic while it is reachable"
            >
              <Select
                allowClear
                options={decoyOptions}
                placeholder="Automatic"
                showSearch={{ optionFilterProp: 'label' }}
              />
            </Form.Item>
            <Row gutter={16}>
              <Col xs={24} sm={8}>
                <Form.Item name="dns_provider" label="DNS provider" rules={[dnsRefRule]}>
                  <Input autoComplete="off" />
                </Form.Item>
              </Col>
              <Col xs={24} sm={8}>
                <Form.Item
                  name="dns_zone_id"
                  label="DNS zone ID"
                  extra="Required to swap the IP later"
                  rules={[dnsRefRule]}
                >
                  <Input autoComplete="off" />
                </Form.Item>
              </Col>
              <Col xs={24} sm={8}>
                <Form.Item name="dns_record_id" label="DNS record ID" rules={[dnsRefRule]}>
                  <Input autoComplete="off" />
                </Form.Item>
              </Col>
            </Row>
            <Form.Item
              name="standby_domains"
              label="Standby domains"
              extra="Replacements in case the domain itself gets blocked. Separate several with commas or spaces."
              // The rule compares with the main domain, so check again when that changes.
              dependencies={['domain']}
              rules={[
                {
                  validator: async (_rule: unknown, domains: string[] | undefined) => {
                    if (!domains) return;
                    if (domains.length > MAX_STANDBY_DOMAINS) {
                      throw new Error(`Use at most ${MAX_STANDBY_DOMAINS} domains`);
                    }
                    const invalid = domains.find((domain) => !isFQDN(domain));
                    if (invalid !== undefined) throw new Error(`"${invalid}" is not a full domain name`);
                    const main = form.getFieldValue('domain') as string | undefined;
                    const all = [main ?? '', ...domains].map((domain) => domain.toLowerCase());
                    if (new Set(all).size !== all.length) {
                      throw new Error('The domains must differ from the main domain and from each other');
                    }
                  },
                },
              ]}
            >
              <Select
                mode="tags"
                open={false}
                tokenSeparators={[',', ' ', '\n']}
                placeholder="standby.example.com"
              />
            </Form.Item>
          </>
        )}

        <Divider titlePlacement="start">{isRelay ? 'Exit inbound' : 'Inbound'}</Divider>
        <Row gutter={16}>
          <Col xs={24} sm={12}>
            <Form.Item
              name="inbound_node_id"
              label={isRelay ? 'Exit node' : 'Node'}
              extra="Node that terminates the connection"
            >
              <Select allowClear options={nodeOptions} showSearch={{ optionFilterProp: 'label' }} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12}>
            <Form.Item
              name="protocol"
              label="Protocol"
              rules={[{ required: true, message: 'Protocol is required' }]}
            >
              <Select
                options={drivers.map((driver) => ({ value: driver.id, label: driver.display_name }))}
              />
            </Form.Item>
          </Col>
        </Row>
        {schema && (
          <SchemaProperties
            // Remount on a protocol change, so no field keeps the rules of the old schema.
            key={protocol}
            schema={schema}
            root={schema}
            path={['inbound']}
            value={inbound ?? requiredDefaults(schema, schema)}
            required
          />
        )}
      </Form>
    </Modal>
  );
}

interface SwapRelayModalProps {
  host: Host;
  onClose: () => void;
}

function SwapRelayModal({ host, onClose }: SwapRelayModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<{ new_ip: string }>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: { new_ip: string }) => {
    setSaving(true);
    try {
      await swapRelayIP(host.id, values);
      message.success(`${host.domain} now points to ${values.new_ip}`);
      onClose();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={`Swap relay IP of ${host.name}`}
      okText="Update DNS"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Flex vertical gap="middle">
        <Alert
          type="warning"
          showIcon
          title={`This changes the public A record of ${host.domain}`}
          description="Set up the relay on the new server first. Clients follow once their DNS cache expires (TTL 60 seconds) and keep their subscription."
        />
        <Form form={form} layout="vertical" onFinish={(values) => void submit(values)}>
          <Form.Item
            name="new_ip"
            label="New IP address"
            extra="Public IPv4 address"
            rules={[
              { required: true, message: 'The new IP address is required' },
              textRule(isIPv4, 'Enter an IPv4 address'),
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

/** Explains why the IP of a relay cannot be swapped, or returns undefined if it can. */
function swapObstacle(host: Host, writable: boolean): string | undefined {
  if (!writable) return 'Your role does not permit changes';
  if (!host.is_whitelist_relay) return 'Only for allowlist relays';
  if (!host.dns_zone_id) return 'This relay has no DNS zone';
  return undefined;
}

export function HostsPage() {
  const { message } = App.useApp();
  const hosts = useApi(listHosts);
  const nodes = useApi(listNodes);
  const protocols = useApi(listProtocols);
  const writable = canWrite(useSession());
  const [adding, setAdding] = useState(false);
  const [swapping, setSwapping] = useState<Host | null>(null);

  // Fall back to the ID, so that a deleted node or a failed request stays visible.
  const nodeName = (id: string) => nodes.data?.find((node) => node.id === id)?.name ?? id;
  const hostName = (id: string) => hosts.data?.find((host) => host.id === id)?.name ?? id;

  const removeHost = async (host: Host) => {
    try {
      await deleteHost(host.id);
      message.success(`Deleted ${host.name}`);
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted the host already.
    hosts.reload();
  };

  const columns: TableProps<Host>['columns'] = [
    { title: 'Name', dataIndex: 'name', sorter: (a, b) => a.name.localeCompare(b.name) },
    { title: 'Domain', dataIndex: 'domain' },
    { title: 'Port', dataIndex: 'port' },
    { title: 'Weight', dataIndex: 'weight', sorter: (a, b) => a.weight - b.weight },
    {
      title: 'Type',
      dataIndex: 'is_whitelist_relay',
      render: (isRelay: boolean) =>
        isRelay ? <Tag color="purple">Allowlist relay</Tag> : <Tag>Direct</Tag>,
    },
    {
      title: 'Relay links',
      key: 'links',
      render: (_, host) =>
        host.is_whitelist_relay ? (
          <Flex vertical>
            <span>Relay: {host.relay_node_id ? nodeName(host.relay_node_id) : '—'}</span>
            <span>Decoy: {host.decoy_host_id ? hostName(host.decoy_host_id) : 'automatic'}</span>
            {host.standby_domains.length > 0 && <span>Standby: {host.standby_domains.join(', ')}</span>}
          </Flex>
        ) : (
          '—'
        ),
    },
    {
      title: 'Inbound',
      key: 'inbound',
      render: (_, { inbound }) => (
        <Flex vertical>
          {inbound.node_id ? `${inbound.tag} on ${nodeName(inbound.node_id)}` : inbound.tag}
          <Typography.Text type="secondary">
            {inbound.protocol} / {inbound.network} / {inbound.security}
          </Typography.Text>
        </Flex>
      ),
    },
    {
      title: 'Status',
      dataIndex: 'enabled',
      render: (enabled: boolean) => (
        <Tag color={enabled ? 'success' : 'default'}>{enabled ? 'Enabled' : 'Disabled'}</Tag>
      ),
    },
    {
      title: '',
      key: 'actions',
      render: (_, host) => {
        const obstacle = swapObstacle(host, writable);
        return (
          <Space>
            <Tooltip title={obstacle}>
              {/* A disabled button fires no mouse events; the span keeps the tooltip working. */}
              <span>
                <Button
                  size="small"
                  icon={<SwapOutlined />}
                  disabled={obstacle !== undefined}
                  onClick={() => setSwapping(host)}
                >
                  Swap relay IP
                </Button>
              </span>
            </Tooltip>
            <Popconfirm
              title={`Delete ${host.name}?`}
              description="It disappears from all subscriptions. Relays using it as decoy switch to automatic selection."
              okText="Delete"
              okButtonProps={{ danger: true }}
              disabled={!writable}
              onConfirm={() => removeHost(host)}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={!writable}
                aria-label={`Delete ${host.name}`}
              />
            </Popconfirm>
          </Space>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="hosts" error={hosts.error} onRetry={hosts.reload} />
      <LoadError what="nodes" error={nodes.error} onRetry={nodes.reload} />
      <LoadError what="protocol drivers" error={protocols.error} onRetry={protocols.reload} />
      <Card
        title="Hosts"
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
              Reload
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              // The form takes its initial values from the driver schemas, so it must
              // not open before they have arrived.
              disabled={!writable || !protocols.data}
              onClick={() => setAdding(true)}
            >
              Add host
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
        <AddHostModal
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
      {swapping && <SwapRelayModal host={swapping} onClose={() => setSwapping(null)} />}
    </Flex>
  );
}
