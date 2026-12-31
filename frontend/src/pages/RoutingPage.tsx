// Routing page: decides on the servers where user traffic leaves the cluster, i.e.
// cascades with fixed exits, the exit for AI domains, speed tiers and WARP. The routing
// presets of the subscriptions page are different: those act on the client.
//
// Data flow: each tab loads its own data when it is first opened. The panel pushes every
// change to the nodes, whose Xray restarts with the new config.
import { DeleteOutlined, PlusOutlined, SettingOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Radio,
  Row,
  Select,
  Switch,
  Table,
  Tabs,
  Tag,
} from 'antd';
import type { FormRule, TableProps } from 'antd';
import { useState } from 'react';
import {
  createCascade,
  createFixedExit,
  createSpeedTier,
  deleteCascade,
  deleteFixedExit,
  deleteSpeedTier,
  errorMessage,
  getAIDomains,
  getTopology,
  getWarp,
  listCascades,
  listFixedExits,
  listNodes,
  listSpeedTiers,
  listSquads,
  listUsers,
  updateAIDomains,
  updateWarp,
} from '../api/client';
import type {
  AIDomainConfig,
  Cascade,
  ClusterNode,
  CreateCascadeRequest,
  CreateSpeedTierRequest,
  FixedExit,
  SpeedTier,
  WarpConfig,
  WarpInput,
  WarpMode,
} from '../api/client';
import { LoadError } from '../components/LoadError';
import { NodeStatusDot } from '../components/NodeStatusDot';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { isFQDN, nameRules } from '../validation';

// Limits enforced by the API.
const MAX_CASCADE_EXITS = 16;
const MAX_AI_FALLBACKS = 16;
const MAX_DOMAINS = 500;
const MAX_MBPS = 100_000;

/** Plain domain names only, as the server refuses patterns. */
const domainListRule: FormRule = {
  validator: async (_rule: unknown, domains: string[] | undefined) => {
    const invalid = domains?.find((domain) => !isFQDN(domain));
    if (invalid !== undefined) throw new Error(`"${invalid}" is not a full domain name`);
    if (domains && domains.length > MAX_DOMAINS) throw new Error(`Use at most ${MAX_DOMAINS} domains`);
  },
};

function nodeOptions(nodes: ClusterNode[]) {
  return nodes.map((node) => ({
    value: node.id,
    label: node.country_code ? `${node.name} (${node.country_code})` : node.name,
  }));
}

/** Other nodes connect to an exit by its address, so nodes without one do not qualify. */
function exitOptions(nodes: ClusterNode[]) {
  return nodeOptions(nodes.filter((node) => node.address !== ''));
}

/** Falls back to the ID, so that the entry stays visible if a list failed to load. */
function nodeName(nodes: ClusterNode[] | undefined, id: string): string {
  return nodes?.find((node) => node.id === id)?.name ?? id;
}

/** All of these are injected by Form.Item. */
interface DomainSelectProps {
  id?: string;
  value?: string[];
  onChange?: (value: string[]) => void;
}

/** Free text list of domains, for use in a Form.Item. */
function DomainSelect({ id, value, onChange }: DomainSelectProps) {
  return (
    <Select
      id={id} // connects the label with the input
      mode="tags"
      open={false}
      tokenSeparators={[',', ' ', '\n']}
      placeholder="example.com"
      value={value}
      onChange={onChange}
    />
  );
}

interface DeleteButtonProps {
  name: string;
  description: string;
  disabled: boolean;
  onConfirm: () => Promise<void>;
}

function DeleteButton({ name, description, disabled, onConfirm }: DeleteButtonProps) {
  return (
    <Popconfirm
      title={`Delete ${name}?`}
      description={description}
      okText="Delete"
      okButtonProps={{ danger: true }}
      disabled={disabled}
      onConfirm={onConfirm}
    >
      <Button size="small" danger icon={<DeleteOutlined />} disabled={disabled} aria-label={`Delete ${name}`} />
    </Popconfirm>
  );
}

/** Returns a function that runs a deletion, reports the outcome and reloads the list. */
function useRemove() {
  const { message } = App.useApp();
  return async (name: string, remove: () => Promise<unknown>, reload: () => void) => {
    try {
      await remove();
      message.success(`Deleted ${name}`);
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted it already.
    reload();
  };
}

interface CascadeModalProps {
  nodes: ClusterNode[];
  /** Entry nodes that have a cascade already; the API allows one each. */
  usedEntries: string[];
  onClose: () => void;
  onCreated: () => void;
}

function CascadeModal({ nodes, usedEntries, onClose, onCreated }: CascadeModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateCascadeRequest>();
  const [saving, setSaving] = useState(false);
  const entry = Form.useWatch('entry_node_id', form);

  const submit = async (values: CreateCascadeRequest) => {
    setSaving(true);
    try {
      const cascade = await createCascade(values);
      message.success(`Created ${cascade.name}`);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Create cascade"
      okText="Create"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateCascadeRequest> form={form} layout="vertical" onFinish={(values) => void submit(values)}>
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="entry_node_id"
          label="Entry node"
          extra="Users connect here. Each node can be the entry of one cascade."
          rules={[{ required: true, message: 'Entry node is required' }]}
        >
          <Select
            options={nodeOptions(nodes.filter((node) => !usedEntries.includes(node.id)))}
            showSearch={{ optionFilterProp: 'label' }}
          />
        </Form.Item>
        <Form.Item
          name="exit_node_ids"
          label="Exit nodes"
          extra="Traffic leaves here; the fastest of several is used. Only nodes with an address are listed."
          dependencies={['entry_node_id']}
          rules={[
            { required: true, message: 'At least one exit node is required' },
            {
              // The entry may be chosen after the exits, so filtering alone is not enough.
              validator: async (_rule: unknown, ids: string[] | undefined) => {
                if (entry && ids?.includes(entry)) throw new Error('The entry node cannot be an exit');
              },
            },
          ]}
        >
          <Select
            mode="multiple"
            maxCount={MAX_CASCADE_EXITS}
            options={exitOptions(nodes).filter(({ value }) => value !== entry)}
            showSearch={{ optionFilterProp: 'label' }}
          />
        </Form.Item>
      </Form>
    </Modal>
  );
}

interface FixedExitForm {
  kind: 'user' | 'squad';
  subject_id: string;
  exit_node_id: string;
}

interface FixedExitModalProps {
  nodes: ClusterNode[];
  users: { value: string; label: string }[];
  squads: { value: string; label: string }[];
  onClose: () => void;
  onCreated: () => void;
}

function FixedExitModal({ nodes, users, squads, onClose, onCreated }: FixedExitModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<FixedExitForm>();
  const [saving, setSaving] = useState(false);
  const kind = Form.useWatch('kind', form) ?? 'user';

  const submit = async (values: FixedExitForm) => {
    setSaving(true);
    try {
      await createFixedExit({
        ...(values.kind === 'user' ? { user_id: values.subject_id } : { squad_id: values.subject_id }),
        exit_node_id: values.exit_node_id,
      });
      message.success('Exit pinned');
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Pin an exit"
      okText="Pin"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<FixedExitForm>
        form={form}
        layout="vertical"
        initialValues={{ kind: 'user' }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="kind" label="Applies to">
          <Radio.Group
            options={[
              { value: 'user', label: 'User' },
              { value: 'squad', label: 'Squad' },
            ]}
            // An ID of the other kind would be sent under the wrong field.
            onChange={() => form.setFieldValue('subject_id', undefined)}
          />
        </Form.Item>
        <Form.Item
          name="subject_id"
          label={kind === 'user' ? 'User' : 'Squad'}
          rules={[{ required: true, message: 'Make a selection' }]}
        >
          <Select options={kind === 'user' ? users : squads} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Form.Item
          name="exit_node_id"
          label="Exit node"
          rules={[{ required: true, message: 'Exit node is required' }]}
        >
          <Select options={exitOptions(nodes)} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function CascadesTab({ writable }: { writable: boolean }) {
  const cascades = useApi(listCascades);
  const fixedExits = useApi(listFixedExits);
  const nodes = useApi(listNodes);
  const users = useApi(listUsers);
  const squads = useApi(listSquads);
  const removeItem = useRemove();
  const [creating, setCreating] = useState<'cascade' | 'fixed-exit' | null>(null);

  const userName = (id: string) => users.data?.find((user) => user.id === id)?.username ?? id;
  const squadName = (id: string) => squads.data?.find((squad) => squad.id === id)?.name ?? id;

  const cascadeColumns: TableProps<Cascade>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    { title: 'Entry', dataIndex: 'entry_node_id', render: (id: string) => nodeName(nodes.data, id) },
    {
      title: 'Exits',
      dataIndex: 'exit_node_ids',
      render: (ids: string[]) => (
        <Flex wrap gap="small">
          {ids.map((id) => (
            <Tag key={id}>{nodeName(nodes.data, id)}</Tag>
          ))}
        </Flex>
      ),
    },
    {
      title: 'Service ports',
      dataIndex: 'links',
      // Shown because the firewall of an exit must let the other nodes in.
      render: (_, { links }) => [...new Set(links.map((link) => link.port))].join(', ') || '—',
    },
    {
      title: '',
      key: 'actions',
      render: (_, cascade) => (
        <DeleteButton
          name={cascade.name}
          description="Traffic of the entry node then leaves there directly."
          disabled={!writable}
          onConfirm={() => removeItem(cascade.name, () => deleteCascade(cascade.id), cascades.reload)}
        />
      ),
    },
  ];

  const fixedExitColumns: TableProps<FixedExit>['columns'] = [
    {
      title: 'Applies to',
      key: 'subject',
      render: (_, fixed) =>
        fixed.user_id ? (
          <>
            <Tag>User</Tag> {userName(fixed.user_id)}
          </>
        ) : (
          <>
            <Tag color="blue">Squad</Tag> {squadName(fixed.squad_id ?? '')}
          </>
        ),
    },
    { title: 'Exit', dataIndex: 'exit_node_id', render: (id: string) => nodeName(nodes.data, id) },
    {
      title: '',
      key: 'actions',
      render: (_, fixed) => (
        <DeleteButton
          name="the fixed exit"
          description="The normal routing applies again."
          disabled={!writable}
          onConfirm={() => removeItem('the fixed exit', () => deleteFixedExit(fixed.id), fixedExits.reload)}
        />
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="cascades" error={cascades.error} onRetry={cascades.reload} />
      <LoadError what="fixed exits" error={fixedExits.error} onRetry={fixedExits.reload} />
      <LoadError what="nodes" error={nodes.error} onRetry={nodes.reload} />
      <LoadError what="users" error={users.error} onRetry={users.reload} />
      <LoadError what="squads" error={squads.error} onRetry={squads.reload} />
      <Card
        title="Cascades"
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data || !cascades.data}
            onClick={() => setCreating('cascade')}
          >
            Create cascade
          </Button>
        }
      >
        <Table<Cascade>
          rowKey="id"
          columns={cascadeColumns}
          dataSource={cascades.data ?? []}
          loading={cascades.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      <Card
        title="Fixed exits"
        extra={
          <Button
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data}
            onClick={() => setCreating('fixed-exit')}
          >
            Pin an exit
          </Button>
        }
      >
        <Table<FixedExit>
          rowKey="id"
          columns={fixedExitColumns}
          dataSource={fixedExits.data ?? []}
          loading={fixedExits.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {creating === 'cascade' && (
        <CascadeModal
          nodes={nodes.data ?? []}
          usedEntries={(cascades.data ?? []).map((cascade) => cascade.entry_node_id)}
          onClose={() => setCreating(null)}
          onCreated={() => {
            setCreating(null);
            cascades.reload();
          }}
        />
      )}
      {creating === 'fixed-exit' && (
        <FixedExitModal
          nodes={nodes.data ?? []}
          users={(users.data ?? []).map(({ id, username }) => ({ value: id, label: username }))}
          squads={(squads.data ?? []).map(({ id, name }) => ({ value: id, label: name }))}
          onClose={() => setCreating(null)}
          onCreated={() => {
            setCreating(null);
            fixedExits.reload();
          }}
        />
      )}
    </Flex>
  );
}

interface AIForm {
  enabled: boolean;
  domains: string[];
  primary_kind: 'country' | 'node';
  primary_country?: string;
  primary_node_id?: string;
  fallback_node_ids: string[];
}

interface AIDomainsFormProps {
  config: AIDomainConfig;
  nodes: ClusterNode[];
  writable: boolean;
  onSaved: (config: AIDomainConfig) => void;
}

function AIDomainsForm({ config, nodes, writable, onSaved }: AIDomainsFormProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<AIForm>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled', form) ?? config.enabled;
  const kind = Form.useWatch('primary_kind', form) ?? (config.primary_node_id ? 'node' : 'country');

  // Nodes without an address cannot be an exit, so their country alone is no option.
  const countries = [
    ...new Set(nodes.filter((node) => node.address && node.country_code).map((node) => node.country_code)),
  ].sort();

  const submit = async (values: AIForm) => {
    setSaving(true);
    try {
      const saved = await updateAIDomains({
        enabled: values.enabled,
        domains: values.domains ?? [],
        // Exactly one of the two may be set. The other field is not rendered.
        primary_country: values.primary_kind === 'country' ? (values.primary_country ?? '') : '',
        primary_node_id: values.primary_kind === 'node' ? (values.primary_node_id ?? '') : '',
        fallback_node_ids: values.fallback_node_ids ?? [],
      });
      onSaved(saved);
      message.success('AI routing saved');
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<AIForm>
      form={form}
      layout="vertical"
      disabled={!writable || saving}
      initialValues={{
        enabled: config.enabled,
        domains: config.domains,
        primary_kind: config.primary_node_id ? 'node' : 'country',
        primary_country: config.primary_country || undefined,
        primary_node_id: config.primary_node_id || undefined,
        fallback_node_ids: config.fallback_node_ids,
      }}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item name="enabled" label="Dedicated exit for AI domains" valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item
        name="domains"
        label="Domains"
        extra="Each includes its subdomains. Separate several with commas or spaces."
        rules={[{ required: enabled, message: 'At least one domain is required' }, domainListRule]}
      >
        <DomainSelect />
      </Form.Item>
      <Form.Item name="primary_kind" label="Primary exit">
        <Radio.Group
          options={[
            { value: 'country', label: 'Any node of a country' },
            { value: 'node', label: 'One node' },
          ]}
        />
      </Form.Item>
      {kind === 'country' ? (
        <Form.Item
          name="primary_country"
          label="Primary country"
          rules={[{ required: enabled, message: 'Primary country is required' }]}
        >
          <Select allowClear showSearch options={countries.map((code) => ({ value: code, label: code }))} />
        </Form.Item>
      ) : (
        <Form.Item
          name="primary_node_id"
          label="Primary node"
          rules={[{ required: enabled, message: 'Primary node is required' }]}
        >
          <Select allowClear options={exitOptions(nodes)} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
      )}
      <Form.Item
        name="fallback_node_ids"
        label="Fallback nodes"
        extra="Used in this order while no primary exit works. Traffic returns once a primary has been healthy for 5 minutes."
      >
        <Select
          mode="multiple"
          maxCount={MAX_AI_FALLBACKS}
          options={exitOptions(nodes)}
          showSearch={{ optionFilterProp: 'label' }}
        />
      </Form.Item>
      <Button type="primary" htmlType="submit" loading={saving}>
        Save
      </Button>
    </Form>
  );
}

function AIDomainsTab({ writable }: { writable: boolean }) {
  const config = useApi(getAIDomains);
  const nodes = useApi(listNodes);
  const active = config.data?.active_node_id;
  return (
    <Flex vertical gap="middle">
      <LoadError what="AI routing" error={config.error} onRetry={config.reload} />
      <LoadError what="nodes" error={nodes.error} onRetry={nodes.reload} />
      <Card
        title="AI domains"
        extra={active && <Tag color="cyan">Active exit: {nodeName(nodes.data, active)}</Tag>}
        loading={(config.loading && !config.data) || (nodes.loading && !nodes.data)}
      >
        {config.data && nodes.data && (
          <AIDomainsForm
            config={config.data}
            nodes={nodes.data}
            writable={writable}
            onSaved={(saved) => config.setData(saved)}
          />
        )}
      </Card>
    </Flex>
  );
}

function SpeedTierModal({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateSpeedTierRequest>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: CreateSpeedTierRequest) => {
    setSaving(true);
    try {
      const tier = await createSpeedTier(values);
      message.success(`Created ${tier.name}`);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Create speed tier"
      okText="Create"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateSpeedTierRequest>
        form={form}
        layout="vertical"
        initialValues={{ min_mbps: 0, max_mbps: 100 }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Row gutter={16}>
          <Col xs={24} sm={12}>
            <Form.Item
              name="min_mbps"
              label="Guaranteed (Mbit/s)"
              dependencies={['max_mbps']}
              rules={[
                { required: true, message: 'Enter a rate, or 0 for none' },
                {
                  validator: async (_rule: unknown, min: number | null) => {
                    const max = form.getFieldValue('max_mbps') as number | null;
                    if (min && max && min > max) throw new Error('Must not exceed the maximum');
                  },
                },
              ]}
            >
              <InputNumber min={0} max={MAX_MBPS} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12}>
            <Form.Item
              name="max_mbps"
              label="Maximum (Mbit/s)"
              extra="0 means unlimited"
              rules={[{ required: true, message: 'Enter a rate, or 0 for unlimited' }]}
            >
              <InputNumber min={0} max={MAX_MBPS} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>
      </Form>
    </Modal>
  );
}

function SpeedTiersTab({ writable }: { writable: boolean }) {
  const tiers = useApi(listSpeedTiers);
  const removeItem = useRemove();
  const [creating, setCreating] = useState(false);

  const columns: TableProps<SpeedTier>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    {
      title: 'Guaranteed',
      dataIndex: 'min_mbps',
      render: (mbps: number) => (mbps === 0 ? '—' : `${mbps} Mbit/s`),
    },
    {
      title: 'Maximum',
      dataIndex: 'max_mbps',
      render: (mbps: number) => (mbps === 0 ? 'Unlimited' : `${mbps} Mbit/s`),
    },
    {
      title: '',
      key: 'actions',
      render: (_, tier) => (
        <DeleteButton
          name={tier.name}
          description="This cannot be undone."
          disabled={!writable}
          onConfirm={() => removeItem(tier.name, () => deleteSpeedTier(tier.id), tiers.reload)}
        />
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="speed tiers" error={tiers.error} onRetry={tiers.reload} />
      {/* Otherwise an admin would believe that creating a tier limits somebody. */}
      <Alert
        type="info"
        showIcon
        title="Speed tiers are not enforced yet"
        description="They can be prepared here, but cannot be assigned to users so far."
      />
      <Card
        title="Speed tiers"
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setCreating(true)}>
            Create tier
          </Button>
        }
      >
        <Table<SpeedTier>
          rowKey="id"
          columns={columns}
          dataSource={tiers.data ?? []}
          loading={tiers.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {creating && (
        <SpeedTierModal
          onClose={() => setCreating(false)}
          onCreated={() => {
            setCreating(false);
            tiers.reload();
          }}
        />
      )}
    </Flex>
  );
}

/** Turns a stored setting into a request. Without a key, the server keeps its own. */
function warpInput(config: WarpConfig): WarpInput {
  return {
    enabled: config.enabled,
    mode: config.mode,
    domains: config.domains,
    endpoint: config.endpoint,
    peer_public_key: config.peer_public_key,
    addresses: config.addresses,
    reserved: config.reserved,
    mtu: config.mtu,
  };
}

interface WarpForm {
  enabled: boolean;
  mode: WarpMode;
  domains: string[];
  private_key?: string;
  endpoint: string;
  peer_public_key: string;
  addresses: string[];
  /** Comma-separated bytes, the form in which WARP tools print them. */
  reserved: string;
}

interface WarpModalProps {
  node: ClusterNode;
  config: WarpConfig;
  onClose: () => void;
  onSaved: () => void;
}

function WarpModal({ node, config, onClose, onSaved }: WarpModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<WarpForm>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled', form) ?? config.enabled;
  const mode = Form.useWatch('mode', form) ?? config.mode;

  const submit = async (values: WarpForm) => {
    setSaving(true);
    try {
      await updateWarp(node.id, {
        ...warpInput(config),
        enabled: values.enabled,
        mode: values.mode,
        // The field is not rendered in mode "all"; keep the list for a later change.
        domains: values.domains ?? config.domains,
        endpoint: values.endpoint ?? '',
        peer_public_key: values.peer_public_key ?? '',
        addresses: values.addresses ?? [],
        reserved: values.reserved ? values.reserved.split(',').map(Number) : [],
        private_key: values.private_key || undefined,
      });
      message.success(`Saved WARP of ${node.name}`);
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={`WARP of ${node.name}`}
      okText="Save"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      // A stray click must not discard a typed key.
      maskClosable={false}
    >
      <Form<WarpForm>
        form={form}
        layout="vertical"
        initialValues={{ ...config, reserved: config.reserved.join(',') }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="enabled" label="Enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="mode" label="Traffic">
          <Radio.Group
            options={[
              { value: 'all', label: 'All traffic' },
              { value: 'domains', label: 'Selected domains' },
            ]}
          />
        </Form.Item>
        {mode === 'domains' && (
          <Form.Item
            name="domains"
            label="Domains"
            extra="Each includes its subdomains"
            rules={[{ required: enabled, message: 'At least one domain is required' }, domainListRule]}
          >
            <DomainSelect />
          </Form.Item>
        )}
        <Form.Item
          name="private_key"
          label="WireGuard private key"
          extra={
            config.has_private_key
              ? 'A key is stored. Leave this empty to keep it.'
              : 'From the WireGuard profile of a WARP account'
          }
          rules={[
            { required: enabled && !config.has_private_key, message: 'A private key is required to enable WARP' },
          ]}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Form.Item name="addresses" label="Tunnel addresses" extra="In CIDR notation, from the same profile">
          <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={2} />
        </Form.Item>
        <Form.Item name="endpoint" label="Endpoint" extra="Empty means the default">
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="peer_public_key" label="Peer public key" extra="Empty means the default">
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="reserved"
          label="Client ID"
          extra="Three bytes such as 12,34,56 if the account needs them"
          rules={[{ pattern: /^\d{1,3},\d{1,3},\d{1,3}$/, message: 'Enter three numbers separated by commas' }]}
        >
          <Input autoComplete="off" />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function WarpTab({ writable }: { writable: boolean }) {
  const { message } = App.useApp();
  // The topology has the nodes and their WARP state in one response.
  const topology = useApi(getTopology);
  const [editing, setEditing] = useState<{ node: ClusterNode; config: WarpConfig } | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const modes = new Map(topology.data?.warp_nodes.map(({ node_id, mode }): [string, WarpMode] => [node_id, mode]));

  /** Loads the setting, then switches it or, without enabled, opens the form. */
  const change = async (node: ClusterNode, enabled?: boolean) => {
    setBusyId(node.id);
    try {
      const config = await getWarp(node.id);
      const incomplete = !config.has_private_key || (config.mode === 'domains' && config.domains.length === 0);
      if (enabled === undefined || (enabled && incomplete)) {
        setEditing({ node, config: { ...config, enabled: enabled ?? config.enabled } });
      } else {
        await updateWarp(node.id, { ...warpInput(config), enabled });
        message.success(`WARP of ${node.name} is ${enabled ? 'on' : 'off'}`);
        topology.reload();
      }
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
  };

  const columns: TableProps<ClusterNode>['columns'] = [
    { title: 'Node', dataIndex: 'name' },
    {
      title: 'Status',
      key: 'status',
      render: (_, node) => <NodeStatusDot status={node.status} enrolled={node.enrolled} />,
    },
    {
      title: 'WARP',
      key: 'warp',
      render: (_, node) => (
        <Switch
          checked={modes.has(node.id)}
          loading={busyId === node.id}
          // One at a time, so that a second click cannot overtake the first.
          disabled={!writable || busyId !== null}
          aria-label={`WARP of ${node.name}`}
          onChange={(checked) => void change(node, checked)}
        />
      ),
    },
    {
      title: 'Traffic',
      key: 'mode',
      render: (_, node) => {
        const mode = modes.get(node.id);
        if (!mode) return '—';
        return <Tag color="magenta">{mode === 'all' ? 'All traffic' : 'Selected domains'}</Tag>;
      },
    },
    {
      title: '',
      key: 'actions',
      render: (_, node) => (
        <Button
          size="small"
          icon={<SettingOutlined />}
          disabled={!writable || busyId !== null}
          onClick={() => void change(node)}
        >
          Configure
        </Button>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="nodes" error={topology.error} onRetry={topology.reload} />
      <Card title="WARP per node">
        <Table<ClusterNode>
          rowKey="id"
          columns={columns}
          dataSource={topology.data?.nodes ?? []}
          loading={topology.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {editing && (
        <WarpModal
          node={editing.node}
          config={editing.config}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            topology.reload();
          }}
        />
      )}
    </Flex>
  );
}

export function RoutingPage() {
  const writable = canWrite(useSession());
  return (
    <Tabs
      // Loads each tab afresh, because a change in one can affect another.
      destroyOnHidden
      items={[
        { key: 'cascades', label: 'Cascades', children: <CascadesTab writable={writable} /> },
        { key: 'ai-domains', label: 'AI Domains', children: <AIDomainsTab writable={writable} /> },
        { key: 'speed-tiers', label: 'Speed Tiers', children: <SpeedTiersTab writable={writable} /> },
        { key: 'warp', label: 'WARP', children: <WarpTab writable={writable} /> },
      ]}
    />
  );
}
