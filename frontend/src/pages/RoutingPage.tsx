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
  Typography,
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
import { navigate, useHash } from '../hooks/useHash';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';
import { isFQDN, nameRules, plainNameRules } from '../validation';

// Limits enforced by the API.
const MAX_CASCADE_EXITS = 16;
const MAX_AI_FALLBACKS = 16;
const MAX_DOMAINS = 500;
const MAX_MBPS = 100_000;

/** Plain domain names only, as the server refuses patterns. */
function domainListRule(t: Translate): FormRule {
  return {
    validator: async (_rule: unknown, domains: string[] | undefined) => {
      const invalid = domains?.find((domain) => !isFQDN(domain));
      if (invalid !== undefined) throw new Error(t('"{value}" is not a full domain name', { value: invalid }));
      if (domains && domains.length > MAX_DOMAINS) throw new Error(t('Use at most {max} domains', { max: MAX_DOMAINS }));
    },
  };
}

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
  const { t } = useI18n();
  return (
    <Popconfirm
      title={t('Delete {name}?', { name: name })}
      description={description}
      okText={t('Delete')}
      okButtonProps={{ danger: true }}
      disabled={disabled}
      onConfirm={onConfirm}
    >
      <Button size="small" danger icon={<DeleteOutlined />} disabled={disabled} aria-label={t('Delete {name}', { name: name })} />
    </Popconfirm>
  );
}

/** Returns a function that runs a deletion, reports the outcome and reloads the list. */
function useRemove() {
  const { t } = useI18n();
  const { message } = App.useApp();
  return async (name: string, remove: () => Promise<unknown>, reload: () => void) => {
    try {
      await remove();
      message.success(t('Deleted {name}', { name: name }));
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
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateCascadeRequest>();
  const [saving, setSaving] = useState(false);
  const entry = Form.useWatch('entry_node_id', form);

  const submit = async (values: CreateCascadeRequest) => {
    setSaving(true);
    try {
      const cascade = await createCascade(values);
      message.success(t('Created {name}', { name: cascade.name }));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Create cascade')}
      okText={t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateCascadeRequest> form={form} layout="vertical" onFinish={(values) => void submit(values)}>
        <Form.Item name="name" label={t('Name')} rules={plainNameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="entry_node_id"
          label={t('Entry node')}
          extra={t('Users connect here. Each node can be the entry of one cascade.')}
          rules={[{ required: true, message: t('Entry node is required') }]}
        >
          <Select
            options={nodeOptions(nodes.filter((node) => !usedEntries.includes(node.id)))}
            showSearch={{ optionFilterProp: 'label' }}
          />
        </Form.Item>
        <Form.Item
          name="exit_node_ids"
          label={t('Exit nodes')}
          extra={t('Traffic leaves here; the fastest of several is used. Only nodes with an address are listed.')}
          dependencies={['entry_node_id']}
          rules={[
            { required: true, message: t('At least one exit node is required') },
            {
              // The entry may be chosen after the exits, so filtering alone is not enough.
              validator: async (_rule: unknown, ids: string[] | undefined) => {
                if (entry && ids?.includes(entry)) throw new Error(t('The entry node cannot be an exit'));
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

/** What a fixed exit applies to; the API has the flag ai_only for it. */
type TrafficMode = 'all' | 'ai_only';

interface TrafficModeSelectProps {
  /** All but the label are injected when used in a Form.Item. */
  id?: string;
  value?: TrafficMode;
  onChange?: (mode: TrafficMode) => void;
  disabled?: boolean;
  loading?: boolean;
  'aria-label'?: string;
}

function TrafficModeSelect(props: TrafficModeSelectProps) {
  const { t } = useI18n();
  return (
    <Select<TrafficMode>
      {...props}
      style={{ minWidth: 190 }}
      options={[
        { value: 'all', label: t('All traffic') },
        { value: 'ai_only', label: t('Only AI sites') },
      ]}
    />
  );
}

interface FixedExitForm {
  traffic_mode: TrafficMode;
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
  const { t } = useI18n();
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
        ai_only: values.traffic_mode === 'ai_only',
      });
      message.success(t('Exit pinned'));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Pin an exit')}
      okText={t('Pin')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<FixedExitForm>
        form={form}
        layout="vertical"
        initialValues={{ kind: 'user', traffic_mode: 'all' }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="kind" label={t('Applies to')}>
          <Radio.Group
            options={[
              { value: 'user', label: t('User') },
              { value: 'squad', label: t('Squad') },
            ]}
            // An ID of the other kind would be sent under the wrong field.
            onChange={() => form.setFieldValue('subject_id', undefined)}
          />
        </Form.Item>
        <Form.Item
          name="subject_id"
          label={kind === 'user' ? t('User') : t('Squad')}
          rules={[{ required: true, message: t('Make a selection') }]}
        >
          <Select options={kind === 'user' ? users : squads} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Form.Item
          name="exit_node_id"
          label={t('Exit node')}
          rules={[{ required: true, message: t('Exit node is required') }]}
        >
          <Select options={exitOptions(nodes)} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Form.Item
          name="traffic_mode"
          label={t('Traffic')}
          extra={t('"Only AI sites" is the same setting as the AI server button in the Telegram bot.')}
        >
          <TrafficModeSelect />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function CascadesTab({ writable }: { writable: boolean }) {
  const { t } = useI18n();
  const cascades = useApi(listCascades);
  const fixedExits = useApi(listFixedExits);
  const nodes = useApi(listNodes);
  const users = useApi(listUsers);
  const squads = useApi(listSquads);
  const removeItem = useRemove();
  const { message } = App.useApp();
  const [changingId, setChangingId] = useState<string | null>(null);

  // The API cannot change a fixed exit and allows one per user or squad, so it is deleted first.
  const changeTrafficMode = async ({ id, ...pin }: FixedExit, mode: TrafficMode) => {
    setChangingId(id);
    try {
      await deleteFixedExit(id);
      try {
        await createFixedExit({ ...pin, ai_only: mode === 'ai_only' });
      } catch (error) {
        await createFixedExit(pin); // better the old pin than none
        throw error;
      }
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setChangingId(null);
      fixedExits.reload(); // also after a failure, as the ID may have changed
    }
  };
  const [creating, setCreating] = useState<'cascade' | 'fixed-exit' | null>(null);

  const userName = (id: string) => users.data?.find((user) => user.id === id)?.username ?? id;
  const squadName = (id: string) => squads.data?.find((squad) => squad.id === id)?.name ?? id;

  const cascadeColumns: TableProps<Cascade>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    { title: t('Entry'), dataIndex: 'entry_node_id', render: (id: string) => nodeName(nodes.data, id) },
    {
      title: t('Exits'),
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
      title: t('Service ports'),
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
          description={t('Traffic of the entry node then leaves there directly.')}
          disabled={!writable}
          onConfirm={() => removeItem(cascade.name, () => deleteCascade(cascade.id), cascades.reload)}
        />
      ),
    },
  ];

  const fixedExitColumns: TableProps<FixedExit>['columns'] = [
    {
      title: t('Applies to'),
      key: 'subject',
      render: (_, fixed) =>
        fixed.user_id ? (
          <>
            <Tag>{t('User')}</Tag> {userName(fixed.user_id)}
          </>
        ) : (
          <>
            <Tag color="blue">{t('Squad')}</Tag> {squadName(fixed.squad_id ?? '')}
          </>
        ),
    },
    { title: t('Exit'), dataIndex: 'exit_node_id', render: (id: string) => nodeName(nodes.data, id) },
    {
      title: t('Traffic'),
      key: 'traffic_mode',
      render: (_, fixed) => (
        <TrafficModeSelect
          aria-label={t('Traffic')}
          value={fixed.ai_only ? 'ai_only' : 'all'}
          loading={changingId === fixed.id}
          disabled={!writable || changingId !== null || fixedExits.loading}
          onChange={(mode) => void changeTrafficMode(fixed, mode)}
        />
      ),
    },
    {
      title: '',
      key: 'actions',
      render: (_, fixed) => (
        <DeleteButton
          name={t('the fixed exit')}
          description={t('The normal routing applies again.')}
          disabled={!writable}
          onConfirm={() => removeItem(t('the fixed exit'), () => deleteFixedExit(fixed.id), fixedExits.reload)}
        />
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('cascades')} error={cascades.error} onRetry={cascades.reload} />
      <LoadError what={t('fixed exits')} error={fixedExits.error} onRetry={fixedExits.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <Card
        title={t('Cascades')}
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data || !cascades.data}
            onClick={() => setCreating('cascade')}
          >
            {t('Create cascade')}
          </Button>
        }
      >
        {/* Otherwise an admin would wonder why a new node is missing among the exits. */}
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          title={t('Exit nodes need an address that the entry nodes can reach')}
          description={t('Give every exit node an IP address or a domain name, and open its service port for the entry nodes. Nodes without an address cannot be chosen as an exit. Cascades must not lead back to their entry node.')}
        />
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
        title={t('Fixed exits')}
        extra={
          <Button
            icon={<PlusOutlined />}
            disabled={!writable || !nodes.data}
            onClick={() => setCreating('fixed-exit')}
          >
            {t('Pin an exit')}
          </Button>
        }
      >
        <Typography.Paragraph type="secondary">
          {t('"Only AI sites" is the same setting as the AI server button in the Telegram bot.')}
        </Typography.Paragraph>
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
  const { t } = useI18n();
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
      message.success(t('AI routing saved'));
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
      <Form.Item name="enabled" label={t('Dedicated exit for AI domains')} valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item
        name="domains"
        label={t('Domains')}
        extra={t('Each includes its subdomains. Separate several with commas or spaces.')}
        rules={[{ required: enabled, message: t('At least one domain is required') }, domainListRule(t)]}
      >
        <DomainSelect />
      </Form.Item>
      <Form.Item name="primary_kind" label={t('Primary exit')}>
        <Radio.Group
          options={[
            { value: 'country', label: t('Any node of a country') },
            { value: 'node', label: t('One node') },
          ]}
        />
      </Form.Item>
      {kind === 'country' ? (
        <Form.Item
          name="primary_country"
          label={t('Primary country')}
          rules={[{ required: enabled, message: t('Primary country is required') }]}
        >
          <Select allowClear showSearch options={countries.map((code) => ({ value: code, label: code }))} />
        </Form.Item>
      ) : (
        <Form.Item
          name="primary_node_id"
          label={t('Primary node')}
          rules={[{ required: enabled, message: t('Primary node is required') }]}
        >
          <Select allowClear options={exitOptions(nodes)} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
      )}
      <Form.Item
        name="fallback_node_ids"
        label={t('Fallback nodes')}
        extra={t('Used in this order while no primary exit works. Traffic returns once a primary has been healthy for 5 minutes.')}
      >
        <Select
          mode="multiple"
          maxCount={MAX_AI_FALLBACKS}
          options={exitOptions(nodes)}
          showSearch={{ optionFilterProp: 'label' }}
        />
      </Form.Item>
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

function AIDomainsTab({ writable }: { writable: boolean }) {
  const { t } = useI18n();
  const config = useApi(getAIDomains);
  const nodes = useApi(listNodes);
  const active = config.data?.active_node_id;
  return (
    <Flex vertical gap="middle">
      <LoadError what={t('AI routing')} error={config.error} onRetry={config.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <Card
        title={t('AI domains')}
        extra={active && <Tag color="cyan">{t('Active exit: {name}', { name: nodeName(nodes.data, active) })}</Tag>}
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
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateSpeedTierRequest>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: CreateSpeedTierRequest) => {
    setSaving(true);
    try {
      const tier = await createSpeedTier(values);
      message.success(t('Created {name}', { name: tier.name }));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Create speed tier')}
      okText={t('Create')}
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
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Row gutter={16}>
          <Col xs={24} sm={12}>
            <Form.Item
              name="min_mbps"
              label={t('Guaranteed (Mbit/s)')}
              dependencies={['max_mbps']}
              rules={[
                { required: true, message: t('Enter a rate, or 0 for none') },
                {
                  validator: async (_rule: unknown, min: number | null) => {
                    const max = form.getFieldValue('max_mbps') as number | null;
                    if (min && max && min > max) throw new Error(t('Must not exceed the maximum'));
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
              label={t('Maximum (Mbit/s)')}
              extra={t('0 means unlimited')}
              rules={[{ required: true, message: t('Enter a rate, or 0 for unlimited') }]}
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
  const { t } = useI18n();
  const tiers = useApi(listSpeedTiers);
  const removeItem = useRemove();
  const [creating, setCreating] = useState(false);

  const columns: TableProps<SpeedTier>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Guaranteed'),
      dataIndex: 'min_mbps',
      render: (mbps: number) => (mbps === 0 ? '—' : t('{mbps} Mbit/s', { mbps })),
    },
    {
      title: t('Maximum'),
      dataIndex: 'max_mbps',
      render: (mbps: number) => (mbps === 0 ? t('unlimited') : t('{mbps} Mbit/s', { mbps })),
    },
    {
      title: '',
      key: 'actions',
      render: (_, tier) => (
        <DeleteButton
          name={tier.name}
          description={t('This cannot be undone.')}
          disabled={!writable}
          onConfirm={() => removeItem(tier.name, () => deleteSpeedTier(tier.id), tiers.reload)}
        />
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('speed tiers')} error={tiers.error} onRetry={tiers.reload} />
      {/* Otherwise an admin would believe that creating a tier limits somebody. */}
      <Alert
        type="info"
        showIcon
        title={t('Speed tiers are not enforced yet')}
        description={t('They can be prepared here, but cannot be assigned to users so far.')}
      />
      <Card
        title={t('Speed tiers')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setCreating(true)}>
            {t('Create tier')}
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
  const { t } = useI18n();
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
      message.success(t('Saved WARP of {name}', { name: node.name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('WARP of {name}', { name: node.name })}
      okText={t('Save')}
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
        <Form.Item name="enabled" label={t('Enabled')} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="mode" label={t('Traffic')}>
          <Radio.Group
            options={[
              { value: 'all', label: t('All traffic') },
              { value: 'domains', label: t('Selected domains') },
            ]}
          />
        </Form.Item>
        {mode === 'domains' && (
          <Form.Item
            name="domains"
            label={t('Domains')}
            extra={t('Each includes its subdomains')}
            rules={[{ required: enabled, message: t('At least one domain is required') }, domainListRule(t)]}
          >
            <DomainSelect />
          </Form.Item>
        )}
        <Form.Item
          name="private_key"
          label={t('WireGuard private key')}
          extra={
            config.has_private_key
              ? t('A key is stored. Leave this empty to keep it.')
              : t('From the WireGuard profile of a WARP account')
          }
          rules={[
            { required: enabled && !config.has_private_key, message: t('A private key is required to enable WARP') },
          ]}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Form.Item name="addresses" label={t('Tunnel addresses')} extra={t('In CIDR notation, from the same profile')}>
          <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={2} />
        </Form.Item>
        <Form.Item name="endpoint" label={t('Endpoint')} extra={t('Empty means the default')}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="peer_public_key" label={t('Peer public key')} extra={t('Empty means the default')}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="reserved"
          label={t('Client ID')}
          extra={t('Three bytes such as 12,34,56 if the account needs them')}
          rules={[{ pattern: /^\d{1,3},\d{1,3},\d{1,3}$/, message: t('Enter three numbers separated by commas') }]}
        >
          <Input autoComplete="off" />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function WarpTab({ writable }: { writable: boolean }) {
  const { t } = useI18n();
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
        message.success(enabled ? t('WARP of {name} is on', { name: node.name }) : t('WARP of {name} is off', { name: node.name }));
        topology.reload();
      }
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
  };

  const columns: TableProps<ClusterNode>['columns'] = [
    { title: t('Node'), dataIndex: 'name' },
    {
      title: t('Status'),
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
          aria-label={t('WARP of {name}', { name: node.name })}
          onChange={(checked) => void change(node, checked)}
        />
      ),
    },
    {
      title: t('Traffic'),
      key: 'mode',
      render: (_, node) => {
        const mode = modes.get(node.id);
        if (!mode) return '—';
        return <Tag color="magenta">{mode === 'all' ? t('All traffic') : t('Selected domains')}</Tag>;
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
          {t('Configure')}
        </Button>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('nodes')} error={topology.error} onRetry={topology.reload} />
      <Card title={t('WARP per node')}>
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

const TABS = ['cascades', 'ai-domains', 'speed-tiers', 'warp'];

export function RoutingPage() {
  const { t } = useI18n();
  const writable = canWrite(useSession());
  const { section } = useHash();
  return (
    <Tabs
      // The tab is part of the URL, so that the quick search can open it.
      activeKey={TABS.includes(section) ? section : TABS[0]}
      onChange={(key) => navigate(`routing/${key}`)}
      // Loads each tab afresh, because a change in one can affect another.
      destroyOnHidden
      items={[
        { key: 'cascades', label: t('Cascades'), children: <CascadesTab writable={writable} /> },
        { key: 'ai-domains', label: t('AI Domains'), children: <AIDomainsTab writable={writable} /> },
        { key: 'speed-tiers', label: t('Speed Tiers'), children: <SpeedTiersTab writable={writable} /> },
        { key: 'warp', label: 'WARP', children: <WarpTab writable={writable} /> },
      ]}
    />
  );
}
