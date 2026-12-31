// Home networks page: private networks behind a node, and who may reach which part.
//
// Data flow: the page loads the networks; a drawer loads the access rules of one of them.
// Every change reaches the gateway node with its next heartbeat. Credentials are only
// sent, never loaded: the configuration files of a new tunnel are shown exactly once.
import { DeleteOutlined, PlusOutlined, SafetyOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Card,
  Drawer,
  Flex,
  Form,
  Input,
  Modal,
  Popconfirm,
  Radio,
  Select,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useCallback, useState } from 'react';
import {
  createAccessRule,
  createHomeNetwork,
  deleteAccessRule,
  deleteHomeNetwork,
  errorMessage,
  listAccessRules,
  listHomeNetworks,
  listNodes,
  listSquads,
  listUsers,
} from '../api/client';
import type {
  AccessRule,
  ClusterNode,
  CreateAccessRuleRequest,
  CreatedHomeNetwork,
  CreateHomeNetworkRequest,
  HomeNetwork,
  HomeNetworkStatus,
  TunnelType,
} from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { nameRules } from '../validation';

// Limits enforced by the API.
const MAX_SUBNETS = 32;
const MAX_ALLOWED_CIDRS = 64;

export const TUNNEL_LABELS: Record<TunnelType, string> = {
  wireguard: 'WireGuard',
  openvpn: 'OpenVPN',
  l2tp_ipsec: 'L2TP/IPsec',
};

const STATUS_COLORS: Record<HomeNetworkStatus, string> = {
  pending: 'default',
  online: 'success',
  degraded: 'warning',
  offline: 'error',
};

function required(label: string) {
  return [{ required: true, message: `${label} is required` }];
}

/** Parameters of the chosen tunnel. Fields of other types are not rendered and not sent. */
function TunnelFields({ type }: { type: TunnelType }) {
  switch (type) {
    case 'wireguard':
      return (
        <>
          <Form.Item
            name={['config', 'endpoint']}
            label="Home endpoint"
            extra="host:port that the node can reach"
            rules={required('Endpoint')}
          >
            <Input autoComplete="off" placeholder="home.example.com:51820" />
          </Form.Item>
          <Form.Item name={['config', 'peer_public_key']} label="Public key of the home router" rules={required('Public key')}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name={['config', 'addresses']}
            label="Tunnel addresses of the node"
            extra="In CIDR notation, for example 10.9.0.2/32"
            rules={required('Tunnel address')}
          >
            <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={2} />
          </Form.Item>
          <Form.Item name={['config', 'private_key']} label="Private key of the node" extra="Leave empty to generate one">
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name={['config', 'preshared_key']} label="Preshared key" extra="Optional">
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </>
      );
    case 'openvpn':
      return (
        <>
          <Form.Item name={['config', 'endpoint']} label="Server" extra="host:port" rules={required('Server')}>
            <Input autoComplete="off" placeholder="home.example.com:1194" />
          </Form.Item>
          <Form.Item name={['config', 'transport']} label="Transport" initialValue="udp">
            <Radio.Group
              options={[
                { value: 'udp', label: 'UDP' },
                { value: 'tcp', label: 'TCP' },
              ]}
            />
          </Form.Item>
          <Form.Item name={['config', 'ca_pem']} label="CA certificate (PEM)" rules={required('CA certificate')}>
            <Input.TextArea rows={3} />
          </Form.Item>
          <Form.Item name={['config', 'client_cert_pem']} label="Client certificate (PEM)" rules={required('Client certificate')}>
            <Input.TextArea rows={3} />
          </Form.Item>
          <Form.Item name={['config', 'client_key_pem']} label="Client key (PEM)" rules={required('Client key')}>
            <Input.TextArea rows={3} />
          </Form.Item>
        </>
      );
    case 'l2tp_ipsec':
      return (
        <>
          <Form.Item name={['config', 'endpoint']} label="Server" extra="Host without a port" rules={required('Server')}>
            <Input autoComplete="off" placeholder="home.example.com" />
          </Form.Item>
          <Form.Item name={['config', 'username']} label="Username" rules={required('Username')}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item name={['config', 'password']} label="Password" rules={required('Password')}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name={['config', 'ipsec_psk']} label="IPsec preshared key" rules={required('Preshared key')}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </>
      );
  }
}

interface NetworkModalProps {
  nodes: ClusterNode[];
  onClose: () => void;
  onCreated: (network: CreatedHomeNetwork) => void;
}

function NetworkModal({ nodes, onClose, onCreated }: NetworkModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateHomeNetworkRequest>();
  const [saving, setSaving] = useState(false);
  const type = Form.useWatch('tunnel_type', form) ?? 'wireguard';

  const submit = async (values: CreateHomeNetworkRequest) => {
    setSaving(true);
    try {
      onCreated(await createHomeNetwork(values));
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Add home network"
      okText="Add"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      // A stray click must not discard typed keys.
      maskClosable={false}
    >
      <Form<CreateHomeNetworkRequest>
        form={form}
        layout="vertical"
        // Drops the values of a tunnel type that is no longer selected; the API refuses them.
        preserve={false}
        initialValues={{ tunnel_type: 'wireguard' }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="node_id"
          label="Gateway node"
          extra="The tunnel ends here. Users reach the network while connected to this node."
          rules={required('Gateway node')}
        >
          <Select
            options={nodes.map(({ id, name }) => ({ value: id, label: name }))}
            showSearch={{ optionFilterProp: 'label' }}
          />
        </Form.Item>
        <Form.Item
          name="subnets"
          label="Subnets"
          extra="Private networks in CIDR notation, for example 192.168.1.0/24"
          rules={required('Subnet')}
        >
          <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_SUBNETS} />
        </Form.Item>
        <Form.Item name="tunnel_type" label="Tunnel">
          <Radio.Group options={Object.entries(TUNNEL_LABELS).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        {/* The key gives each type its own fields, so that no value moves to another type. */}
        <TunnelFields key={type} type={type} />
      </Form>
    </Modal>
  );
}

/** Next steps after creating a network. This is the only time the files are available. */
function CreatedModal({ network, onClose }: { network: CreatedHomeNetwork; onClose: () => void }) {
  return (
    <Modal
      open
      width={720}
      title={`${network.name} was added`}
      onCancel={onClose}
      maskClosable={false}
      footer={
        <Button type="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <Flex vertical gap="middle">
        {network.config.public_key && (
          <div>
            Enter this public key of the node in the home router:
            <Typography.Paragraph code copyable style={{ marginBottom: 0 }}>
              {network.config.public_key}
            </Typography.Paragraph>
          </div>
        )}
        {network.files.length > 0 && (
          <Alert
            type="warning"
            showIcon
            title="Install these files on the node now"
            description="The agent does not set up this tunnel. The files contain credentials, must be readable by root only, and are not shown again."
          />
        )}
        {network.files.map(({ path, content }) => (
          <div key={path}>
            <Typography.Text strong copyable={{ text: content }}>
              {path}
            </Typography.Text>
            <pre style={{ margin: '4px 0 0', padding: 8, overflow: 'auto', maxHeight: 200 }}>{content}</pre>
          </div>
        ))}
        <span>Nobody can reach the network until you add access rules.</span>
      </Flex>
    </Modal>
  );
}

interface Option {
  value: string;
  label: string;
}

interface RulesDrawerProps {
  network: HomeNetwork;
  users: Option[];
  squads: Option[];
  writable: boolean;
  onClose: () => void;
}

function RulesDrawer({ network, users, squads, writable, onClose }: RulesDrawerProps) {
  const { message } = App.useApp();
  const fetchRules = useCallback((signal: AbortSignal) => listAccessRules(network.id, signal), [network.id]);
  const rules = useApi(fetchRules);
  const [form] = Form.useForm<CreateAccessRuleRequest>();
  const [saving, setSaving] = useState(false);
  const kind = Form.useWatch('principal_type', form) ?? 'user';

  // Falls back to the ID, so that a rule stays recognizable if a list failed to load.
  const principalName = (rule: AccessRule) =>
    (rule.principal_type === 'user' ? users : squads).find(({ value }) => value === rule.principal_id)?.label ??
    rule.principal_id;

  const submit = async (values: CreateAccessRuleRequest) => {
    setSaving(true);
    try {
      await createAccessRule(network.id, values);
      message.success('Access allowed');
      form.resetFields();
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
    rules.reload();
  };

  const revoke = async (rule: AccessRule) => {
    try {
      await deleteAccessRule(network.id, rule.id);
      message.success('Access revoked');
    } catch (error) {
      message.error(errorMessage(error));
    }
    rules.reload();
  };

  const columns: TableProps<AccessRule>['columns'] = [
    {
      title: 'Who',
      key: 'principal',
      render: (_, rule) => (
        <>
          <Tag color={rule.principal_type === 'squad' ? 'blue' : undefined}>
            {rule.principal_type === 'squad' ? 'Squad' : 'User'}
          </Tag>{' '}
          {principalName(rule)}
        </>
      ),
    },
    { title: 'May reach', dataIndex: 'allowed_cidrs', render: (cidrs: string[]) => cidrs.join(', ') },
    {
      title: '',
      key: 'actions',
      render: (_, rule) => (
        <Popconfirm
          title={`Revoke the access of ${principalName(rule)}?`}
          okText="Revoke"
          okButtonProps={{ danger: true }}
          disabled={!writable}
          onConfirm={() => revoke(rule)}
        >
          <Button
            size="small"
            danger
            icon={<DeleteOutlined />}
            disabled={!writable}
            aria-label={`Revoke the access of ${principalName(rule)}`}
          />
        </Popconfirm>
      ),
    },
  ];

  return (
    <Drawer open size="large" title={`Access to ${network.name}`} onClose={onClose}>
      <Flex vertical gap="middle">
        <LoadError what="access rules" error={rules.error} onRetry={rules.reload} />
        <Alert
          type="info"
          showIcon
          title="Everybody without a rule is blocked"
          description="Users must open home devices by IP address. Their routing preset must not keep local networks off the VPN, which the default preset does."
        />
        <Table<AccessRule>
          rowKey="id"
          columns={columns}
          dataSource={rules.data ?? []}
          loading={rules.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
        <Form<CreateAccessRuleRequest>
          form={form}
          layout="vertical"
          disabled={!writable || saving}
          initialValues={{ principal_type: 'user' }}
          onFinish={(values) => void submit(values)}
        >
          <Form.Item name="principal_type" label="Allow">
            <Radio.Group
              options={[
                { value: 'user', label: 'User' },
                { value: 'squad', label: 'Squad' },
              ]}
              // An ID of the other kind would be sent under the wrong type.
              onChange={() => form.setFieldValue('principal_id', undefined)}
            />
          </Form.Item>
          <Form.Item name="principal_id" label={kind === 'user' ? 'User' : 'Squad'} rules={required('A selection')}>
            <Select options={kind === 'user' ? users : squads} showSearch={{ optionFilterProp: 'label' }} />
          </Form.Item>
          <Form.Item
            name="allowed_cidrs"
            label="Addresses"
            extra={`Single addresses or networks within ${network.subnets.join(', ')}. Allow only what is needed.`}
            rules={required('An address')}
          >
            <Select
              mode="tags"
              tokenSeparators={[',', ' ']}
              maxCount={MAX_ALLOWED_CIDRS}
              options={network.subnets.map((subnet) => ({ value: subnet, label: subnet }))}
            />
          </Form.Item>
          <Button type="primary" htmlType="submit" loading={saving}>
            Allow access
          </Button>
        </Form>
      </Flex>
    </Drawer>
  );
}

export function HomeNetworksPage() {
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const networks = useApi(listHomeNetworks);
  const nodes = useApi(listNodes);
  const users = useApi(listUsers);
  const squads = useApi(listSquads);
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<CreatedHomeNetwork | null>(null);
  const [selected, setSelected] = useState<HomeNetwork | null>(null);

  const remove = async (network: HomeNetwork) => {
    try {
      await deleteHomeNetwork(network.id);
      message.success(`Deleted ${network.name}`);
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted it already.
    networks.reload();
  };

  const columns: TableProps<HomeNetwork>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    {
      title: 'Gateway node',
      dataIndex: 'node_id',
      render: (id: string) => nodes.data?.find((node) => node.id === id)?.name ?? id,
    },
    { title: 'Tunnel', dataIndex: 'tunnel_type', render: (type: TunnelType) => TUNNEL_LABELS[type] },
    { title: 'Interface', dataIndex: 'interface', render: (name: string) => name || '—' },
    { title: 'Subnets', dataIndex: 'subnets', render: (subnets: string[]) => subnets.join(', ') },
    {
      // Named after the node, because nobody reports the state of the tunnel itself.
      title: 'Node status',
      dataIndex: 'status',
      render: (status: HomeNetworkStatus) => <Tag color={STATUS_COLORS[status]}>{status}</Tag>,
    },
    {
      title: '',
      key: 'actions',
      render: (_, network) => (
        <Flex gap="small">
          <Button size="small" icon={<SafetyOutlined />} onClick={() => setSelected(network)}>
            Access
          </Button>
          <Popconfirm
            title={`Delete ${network.name}?`}
            description="Its access rules are deleted as well."
            okText="Delete"
            okButtonProps={{ danger: true }}
            disabled={!writable}
            onConfirm={() => remove(network)}
          >
            <Button
              size="small"
              danger
              icon={<DeleteOutlined />}
              disabled={!writable}
              aria-label={`Delete ${network.name}`}
            />
          </Popconfirm>
        </Flex>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="home networks" error={networks.error} onRetry={networks.reload} />
      <LoadError what="nodes" error={nodes.error} onRetry={nodes.reload} />
      <LoadError what="users" error={users.error} onRetry={users.reload} />
      <LoadError what="squads" error={squads.error} onRetry={squads.reload} />
      <Card
        title="Home networks"
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data}
            onClick={() => setCreating(true)}
          >
            Add home network
          </Button>
        }
      >
        <Table<HomeNetwork>
          rowKey="id"
          columns={columns}
          dataSource={networks.data ?? []}
          loading={networks.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {creating && (
        <NetworkModal
          nodes={nodes.data ?? []}
          onClose={() => setCreating(false)}
          onCreated={(network) => {
            setCreating(false);
            setCreated(network);
            networks.reload();
          }}
        />
      )}
      {created && <CreatedModal network={created} onClose={() => setCreated(null)} />}
      {selected && (
        <RulesDrawer
          network={selected}
          users={(users.data ?? []).map(({ id, username }) => ({ value: id, label: username }))}
          squads={(squads.data ?? []).map(({ id, name }) => ({ value: id, label: name }))}
          writable={writable}
          onClose={() => setSelected(null)}
        />
      )}
    </Flex>
  );
}
