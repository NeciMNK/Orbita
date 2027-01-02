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
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';
import { plainNameRules } from '../validation';

// Limits enforced by the API.
const MAX_SUBNETS = 32;
const MAX_ALLOWED_CIDRS = 64;

export const TUNNEL_LABELS: Record<TunnelType, string> = {
  wireguard: 'WireGuard',
  openvpn: 'OpenVPN',
  l2tp_ipsec: 'L2TP/IPsec',
  ikev2_ipsec: 'IKEv2/IPsec',
};

const STATUS_COLORS: Record<HomeNetworkStatus, string> = {
  pending: 'default',
  online: 'success',
  degraded: 'warning',
  offline: 'error',
};

function required(t: Translate, label: string) {
  return [{ required: true, message: t('Required: {label}', { label }) }];
}

/** Parameters of the chosen tunnel. Fields of other types are not rendered and not sent. */
function TunnelFields({ type }: { type: TunnelType }) {
  const { t } = useI18n();
  switch (type) {
    case 'wireguard':
      return (
        <>
          <Form.Item
            name={['config', 'endpoint']}
            label={t('Home endpoint')}
            extra={t('host:port that the node can reach')}
            rules={required(t, t('Endpoint'))}
          >
            <Input autoComplete="off" placeholder="home.example.com:51820" />
          </Form.Item>
          <Form.Item name={['config', 'peer_public_key']} label={t('Public key of the home router')} rules={required(t, t('Public key'))}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name={['config', 'addresses']}
            label={t('Tunnel addresses of the node')}
            extra={t('In CIDR notation, for example 10.9.0.2/32')}
            rules={required(t, t('Tunnel address'))}
          >
            <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={2} />
          </Form.Item>
          <Form.Item name={['config', 'private_key']} label={t('Private key of the node')} extra={t('Leave empty to generate one')}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name={['config', 'preshared_key']} label={t('Preshared key')} extra={t('Optional')}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </>
      );
    case 'openvpn':
      return (
        <>
          <Form.Item name={['config', 'endpoint']} label={t('Server')} extra={t('host:port')} rules={required(t, t('Server'))}>
            <Input autoComplete="off" placeholder="home.example.com:1194" />
          </Form.Item>
          <Form.Item name={['config', 'transport']} label={t('Transport')} initialValue="udp">
            <Radio.Group
              options={[
                { value: 'udp', label: 'UDP' },
                { value: 'tcp', label: 'TCP' },
              ]}
            />
          </Form.Item>
          <Form.Item name={['config', 'ca_pem']} label={t('CA certificate (PEM)')} rules={required(t, t('CA certificate'))}>
            <Input.TextArea rows={3} />
          </Form.Item>
          <Form.Item name={['config', 'client_cert_pem']} label={t('Client certificate (PEM)')} rules={required(t, t('Client certificate'))}>
            <Input.TextArea rows={3} />
          </Form.Item>
          <Form.Item name={['config', 'client_key_pem']} label={t('Client key (PEM)')} rules={required(t, t('Client key'))}>
            <Input.TextArea rows={3} />
          </Form.Item>
        </>
      );
    case 'l2tp_ipsec':
      return (
        <>
          <Form.Item name={['config', 'endpoint']} label={t('Server')} extra={t('Host without a port')} rules={required(t, t('Server'))}>
            <Input autoComplete="off" placeholder="home.example.com" />
          </Form.Item>
          <Form.Item name={['config', 'username']} label={t('Username')} rules={required(t, t('Username'))}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item name={['config', 'password']} label={t('Password')} rules={required(t, t('Password'))}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name={['config', 'ipsec_psk']} label={t('IPsec preshared key')} rules={required(t, t('Preshared key'))}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </>
      );
    case 'ikev2_ipsec':
      return (
        <>
          <Form.Item name={['config', 'endpoint']} label={t('Server')} extra={t('Host without a port')} rules={required(t, t('Server'))}>
            <Input autoComplete="off" placeholder="home.example.com" />
          </Form.Item>
          <Form.Item name={['config', 'ipsec_psk']} label={t('Pre-shared key (PSK)')} rules={required(t, t('Preshared key'))}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name={['config', 'local_id']} label={t('Local identity')} extra={t('Optional')}>
            <Input autoComplete="off" placeholder="@orbita-node" />
          </Form.Item>
          <Form.Item name={['config', 'remote_id']} label={t('Remote identity')} extra={t('Optional')}>
            <Input autoComplete="off" placeholder="home.example.com" />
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
  const { t } = useI18n();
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
      title={t('Add home network')}
      okText={t('Add')}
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
        <Form.Item name="name" label={t('Name')} rules={plainNameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="node_id"
          label={t('Gateway node')}
          extra={t('The tunnel ends here. Users reach the network while connected to this node.')}
          rules={required(t, t('Gateway node'))}
        >
          <Select
            options={nodes.map(({ id, name }) => ({ value: id, label: name }))}
            showSearch={{ optionFilterProp: 'label' }}
          />
        </Form.Item>
        <Form.Item
          name="subnets"
          label={t('Subnets')}
          extra={t('Private networks in CIDR notation, for example 192.168.1.0/24')}
          rules={required(t, t('Subnet'))}
        >
          <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_SUBNETS} />
        </Form.Item>
        <Form.Item name="tunnel_type" label={t('Tunnel')}>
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
  const { t } = useI18n();
  return (
    <Modal
      open
      width={720}
      title={t('{name} was added', { name: network.name })}
      onCancel={onClose}
      maskClosable={false}
      footer={
        <Button type="primary" onClick={onClose}>
          {t('Done')}
        </Button>
      }
    >
      <Flex vertical gap="middle">
        {network.config.public_key && (
          <div>
            {t('Enter this public key of the node in the home router:')}
            <Typography.Paragraph code copyable style={{ marginBottom: 0 }}>
              {network.config.public_key}
            </Typography.Paragraph>
          </div>
        )}
        {network.files.length > 0 && (
          <Alert
            type="warning"
            showIcon
            title={t('Install these files on the node now')}
            description={t('The agent does not set up this tunnel. The files contain credentials, must be readable by root only, and are not shown again.')}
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
        <span>{t('Nobody can reach the network until you add access rules.')}</span>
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
  const { t } = useI18n();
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
      message.success(t('Access allowed'));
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
      message.success(t('Access revoked'));
    } catch (error) {
      message.error(errorMessage(error));
    }
    rules.reload();
  };

  const columns: TableProps<AccessRule>['columns'] = [
    {
      title: t('Who'),
      key: 'principal',
      render: (_, rule) => (
        <>
          <Tag color={rule.principal_type === 'squad' ? 'blue' : undefined}>
            {rule.principal_type === 'squad' ? t('Squad') : t('User')}
          </Tag>{' '}
          {principalName(rule)}
        </>
      ),
    },
    { title: t('May reach'), dataIndex: 'allowed_cidrs', render: (cidrs: string[]) => cidrs.join(', ') },
    {
      title: '',
      key: 'actions',
      render: (_, rule) => (
        <Popconfirm
          title={t('Revoke the access of {name}?', { name: principalName(rule) })}
          okText={t('Revoke')}
          okButtonProps={{ danger: true }}
          disabled={!writable}
          onConfirm={() => revoke(rule)}
        >
          <Button
            size="small"
            danger
            icon={<DeleteOutlined />}
            disabled={!writable}
            aria-label={t('Revoke the access of {name}', { name: principalName(rule) })}
          />
        </Popconfirm>
      ),
    },
  ];

  return (
    <Drawer open size="large" title={t('Access to {name}', { name: network.name })} onClose={onClose}>
      <Flex vertical gap="middle">
        <LoadError what={t('access rules')} error={rules.error} onRetry={rules.reload} />
        <Alert
          type="info"
          showIcon
          title={t('Everybody without a rule is blocked')}
          description={t('Users must open home devices by IP address. Their routing preset must not keep local networks off the VPN, which the default preset does.')}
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
          <Form.Item name="principal_type" label={t('Allow')}>
            <Radio.Group
              options={[
                { value: 'user', label: t('User') },
                { value: 'squad', label: t('Squad') },
              ]}
              // An ID of the other kind would be sent under the wrong type.
              onChange={() => form.setFieldValue('principal_id', undefined)}
            />
          </Form.Item>
          <Form.Item name="principal_id" label={kind === 'user' ? t('User') : t('Squad')} rules={required(t, t('A selection'))}>
            <Select options={kind === 'user' ? users : squads} showSearch={{ optionFilterProp: 'label' }} />
          </Form.Item>
          <Form.Item
            name="allowed_cidrs"
            label={t('Addresses')}
            extra={t('Single addresses or networks within {subnets}. Allow only what is needed.', { subnets: network.subnets.join(', ') })}
            rules={required(t, t('An address'))}
          >
            <Select
              mode="tags"
              tokenSeparators={[',', ' ']}
              maxCount={MAX_ALLOWED_CIDRS}
              options={network.subnets.map((subnet) => ({ value: subnet, label: subnet }))}
            />
          </Form.Item>
          <Button type="primary" htmlType="submit" loading={saving}>
            {t('Allow access')}
          </Button>
        </Form>
      </Flex>
    </Drawer>
  );
}

export function HomeNetworksPage() {
  const { t } = useI18n();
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
      message.success(t('Deleted {name}', { name: network.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted it already.
    networks.reload();
  };

  const columns: TableProps<HomeNetwork>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Gateway node'),
      dataIndex: 'node_id',
      render: (id: string) => nodes.data?.find((node) => node.id === id)?.name ?? id,
    },
    { title: t('Tunnel'), dataIndex: 'tunnel_type', render: (type: TunnelType) => TUNNEL_LABELS[type] },
    { title: t('Interface'), dataIndex: 'interface', render: (name: string) => name || '—' },
    { title: t('Subnets'), dataIndex: 'subnets', render: (subnets: string[]) => subnets.join(', ') },
    {
      // Named after the node, because nobody reports the state of the tunnel itself.
      title: t('Node status'),
      dataIndex: 'status',
      render: (status: HomeNetworkStatus) => <Tag color={STATUS_COLORS[status]}>{t(status)}</Tag>,
    },
    {
      title: '',
      key: 'actions',
      render: (_, network) => (
        <Flex gap="small">
          <Button size="small" icon={<SafetyOutlined />} onClick={() => setSelected(network)}>
            {t('Access')}
          </Button>
          <Popconfirm
            title={t('Delete {name}?', { name: network.name })}
            description={t('Its access rules are deleted as well.')}
            okText={t('Delete')}
            okButtonProps={{ danger: true }}
            disabled={!writable}
            onConfirm={() => remove(network)}
          >
            <Button
              size="small"
              danger
              icon={<DeleteOutlined />}
              disabled={!writable}
              aria-label={t('Delete {name}', { name: network.name })}
            />
          </Popconfirm>
        </Flex>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('home networks')} error={networks.error} onRetry={networks.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <Card
        title={t('Home networks')}
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data}
            onClick={() => setCreating(true)}
          >
            {t('Add home network')}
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
