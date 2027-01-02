// Squads page: groups of users that share a routing preset, a billing policy and connections.
//
// Data flow: squads, presets and users are loaded separately. A squad refers to its preset by ID,
// and its members are found through the squad_ids of the users. The server combines the policies of
// all squads of a user; this page only edits the single ones.
import { EditOutlined, PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Col, Flex, Form, Input, InputNumber, Modal, Row, Select, Switch, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { useEffect, useRef, useState } from 'react';
import { createSquad, errorMessage, listHosts, listRoutingPresets, listSquads, listUsers, updateSquad } from '../api/client';
import type { Host, RoutingPreset, Squad, User } from '../api/client';
import { HostSelect } from '../components/HostSelect';
import { LoadError } from '../components/LoadError';
import { formatMoney, toCents } from '../format';
import { useApi } from '../hooks/useApi';
import type { ApiState } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { currencyCodeRule, plainNameRules, textRule, upperCase } from '../validation';

const MAX_PRICE = 1_000_000_000; // enforced by the API

// The API accepts any name; these are the ones the panel knows.
const FEATURES: Record<string, MessageKey> = {
  all_nodes: 'All nodes',
  priority_routing: 'Priority routing',
  ai_pin: 'Pinned AI exit',
  home_networks: 'Home networks',
  speed_boost: 'Speed boost',
  unlimited_traffic: 'Unlimited traffic',
  payment_grace: 'Payment grace period',
  server_infra: 'Server infrastructure',
};

interface SquadForm {
  name: string;
  slug?: string;
  price?: number | null;
  currency?: string;
  discount_pct?: number | null;
  grace_days?: number | null;
  billing_exempt: boolean;
  hide_billing_ui: boolean;
  unlimited_while_member: boolean;
  grants_trusted: boolean;
  bound_host_ids?: string[];
  features?: string[];
  routing_preset_id?: string | null;
  is_default_free: boolean;
  user_ids?: string[];
}

const NEW_SQUAD: Partial<SquadForm> = {
  price: 0,
  currency: 'RUB',
  discount_pct: 0,
  grace_days: 0,
  billing_exempt: false,
  hide_billing_ui: false,
  unlimited_while_member: false,
  grants_trusted: false,
  bound_host_ids: [],
  features: [],
  is_default_free: false,
};

interface SquadModalProps {
  /** The squad to edit; absent to create one. */
  squad?: Squad;
  presets: RoutingPreset[];
  users: ApiState<User[]>;
  hosts: ApiState<Host[]>;
  onClose: () => void;
  onSaved: () => void;
}

function SquadModal({ squad, presets, users, hosts, onClose, onSaved }: SquadModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<SquadForm>();
  const [saving, setSaving] = useState(false);
  // Not isFieldTouched: setting a value from code can count as a touch, too.
  const membersChanged = useRef(false);

  // The users may arrive after the modal has opened. Members chosen by then are kept.
  useEffect(() => {
    if (squad && users.data && !membersChanged.current) {
      const members = users.data.filter((user) => user.squad_ids.includes(squad.id));
      form.setFieldValue('user_ids', members.map((user) => user.id));
    }
  }, [form, squad, users.data]);

  const submit = async (values: SquadForm) => {
    setSaving(true);
    const body = {
      name: values.name,
      slug: values.slug ?? '',
      monthly_price_cents: toCents(values.price ?? 0),
      currency: values.currency ?? '',
      discount_pct: values.discount_pct ?? 0,
      grace_days: values.grace_days ?? 0,
      billing_exempt: values.billing_exempt,
      hide_billing_ui: values.hide_billing_ui,
      unlimited_while_member: values.unlimited_while_member,
      grants_trusted: values.grants_trusted,
      bound_host_ids: values.bound_host_ids ?? [],
      features: values.features ?? [],
      routing_preset_id: values.routing_preset_id ?? null,
      is_default_free: values.is_default_free,
      // Left out if unchanged: the list replaces all members and may be outdated or not loaded.
      ...(membersChanged.current && { user_ids: values.user_ids ?? [] }),
    };
    try {
      const saved = squad ? await updateSquad(squad.id, body) : await createSquad(body);
      message.success(t(squad ? 'Saved {name}' : 'Created {name}', { name: saved.name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      width={720}
      title={squad ? t('Edit {name}', { name: squad.name }) : t('Create squad')}
      okText={squad ? t('Save') : t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('hosts')} error={hosts.error} onRetry={hosts.reload} />
      <Form<SquadForm>
        form={form}
        layout="vertical"
        initialValues={squad ? { ...squad, price: squad.monthly_price_cents / 100 } : NEW_SQUAD}
        onValuesChange={(changed: Partial<SquadForm>) => {
          if ('user_ids' in changed) membersChanged.current = true;
        }}
        onFinish={(values) => void submit(values)}
      >
        <Row gutter={16}>
          <Col xs={24} md={14}>
            <Form.Item name="name" label={t('Name')} rules={plainNameRules(t, t('Name'))}>
              <Input autoFocus autoComplete="off" />
            </Form.Item>
          </Col>
          <Col xs={24} md={10}>
            <Form.Item
              name="slug"
              label={t('Short name for integrations')}
              rules={[
                textRule((text) => /^[a-z0-9][a-z0-9_-]{0,31}$/.test(text), t('Use 1-32 characters of a-z, 0-9, "_" and "-"')),
              ]}
            >
              <Input autoComplete="off" placeholder={t('Optional')} />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item name="price" label={t('Price per month')}>
              <InputNumber min={0} max={MAX_PRICE} precision={2} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={12} md={8}>
            <Form.Item
              name="currency"
              label={t('Currency')}
              normalize={upperCase}
              dependencies={['price']}
              rules={[
                currencyCodeRule(t),
                ({ getFieldValue }) => ({
                  required: Number(getFieldValue('price') ?? 0) > 0,
                  message: t('Currency is required'),
                }),
              ]}
            >
              <Input maxLength={3} autoComplete="off" placeholder="RUB" />
            </Form.Item>
          </Col>
          <Col xs={12} md={8}>
            <Form.Item name="discount_pct" label={t('Discount')}>
              <InputNumber min={0} max={100} precision={0} suffix="%" style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item
              name="grace_days"
              label={t('Grace period (days)')}
              extra={t('Extra days after expiry before lockout or downgrade to the free plan')}
            >
              <InputNumber min={0} max={3650} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item
              name="billing_exempt"
              label={t('Does not pay')}
              extra={t('Applies even if another squad of the user has a price')}
              valuePropName="checked"
            >
              <Switch />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item
              name="hide_billing_ui"
              label={t('Hide billing')}
              extra={t('No prices and payment reminders for members')}
              valuePropName="checked"
            >
              <Switch />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item
              name="unlimited_while_member"
              label={t('Never expires while in the squad')}
              extra={t('The expiry date applies again after leaving')}
              valuePropName="checked"
            >
              <Switch />
            </Form.Item>
          </Col>
          <Col xs={24} md={8}>
            <Form.Item
              name="grants_trusted"
              label={t('Trusted user')}
              extra={t('All members are treated as trusted')}
              valuePropName="checked"
            >
              <Switch />
            </Form.Item>
          </Col>
        </Row>
        <Form.Item
          name="bound_host_ids"
          label={t('Bound connections')}
          extra={t('Members get only these. With several squads, the lists are combined and each connection appears once.')}
        >
          <HostSelect hosts={hosts.data} />
        </Form.Item>
        <Form.Item name="features" label={t('Extra features')}>
          <Select
            mode="multiple"
            allowClear
            showSearch={{ optionFilterProp: 'label' }}
            options={Object.entries(FEATURES).map(([value, label]) => ({ value, label: t(label) }))}
          />
        </Form.Item>
        <Form.Item name="routing_preset_id" label={t('Routing preset')}>
          <Select
            allowClear
            placeholder={t('Default policy')}
            options={presets.map(({ id, name }) => ({ value: id, label: name }))}
          />
        </Form.Item>
        <Form.Item name="user_ids" label={t('Members')}>
          <Select
            mode="multiple"
            allowClear
            loading={users.loading}
            // An empty list would look like a squad without members.
            disabled={!users.data}
            showSearch={{ optionFilterProp: 'label' }}
            options={users.data?.map(({ id, username }) => ({ value: id, label: username }))}
          />
        </Form.Item>
        <Form.Item name="is_default_free" label={t('Default free squad')} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function PolicyTags({ squad }: { squad: Squad }) {
  const { t } = useI18n();
  return (
    <Flex wrap gap={4}>
      {squad.is_system && <Tag>{t('Built-in')}</Tag>}
      {squad.is_default_free && <Tag color="blue">{t('Default free squad')}</Tag>}
      {squad.billing_exempt && <Tag color="green">{t('Does not pay')}</Tag>}
      {squad.hide_billing_ui && <Tag color="purple">{t('Billing hidden')}</Tag>}
      {squad.unlimited_while_member && <Tag color="cyan">{t('No expiry')}</Tag>}
      {squad.grants_trusted && <Tag color="green">{t('Trusted')}</Tag>}
      {squad.bound_host_ids.length > 0 && <Tag>{t('Connections: {count}', { count: squad.bound_host_ids.length })}</Tag>}
      {squad.discount_pct > 0 && <Tag color="gold">{t('Discount {percent}%', { percent: squad.discount_pct })}</Tag>}
      {squad.grace_days > 0 && <Tag color="orange">{t('Grace {days}d', { days: squad.grace_days })}</Tag>}
    </Flex>
  );
}

export function SquadsPage() {
  const { t } = useI18n();
  const presets = useApi(listRoutingPresets);
  const squads = useApi(listSquads);
  const users = useApi(listUsers);
  const hosts = useApi(listHosts);
  const writable = canWrite(useSession());
  const [editing, setEditing] = useState<Squad | 'new' | null>(null);

  const squadColumns: TableProps<Squad>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Price per month'),
      key: 'price',
      render: (_, squad) =>
        squad.monthly_price_cents > 0 ? formatMoney(squad.monthly_price_cents, squad.currency) : '—',
    },
    { title: t('Policy'), key: 'policy', render: (_, squad) => <PolicyTags squad={squad} /> },
    {
      title: t('Extra features'),
      dataIndex: 'features',
      render: (features: string[]) => (
        <Flex wrap gap={4} style={{ maxWidth: 320 }}>
          {features.length === 0
            ? '—'
            : features.map((name) => (
                <Tag key={name}>{Object.hasOwn(FEATURES, name) ? t(FEATURES[name]) : name}</Tag>
              ))}
        </Flex>
      ),
    },
    {
      title: t('Routing preset'),
      dataIndex: 'routing_preset_id',
      render: (id: string | null) =>
        id ? (presets.data?.find((preset) => preset.id === id)?.name ?? id) : t('Default policy'),
    },
    { title: t('Members'), dataIndex: 'member_count' },
    {
      key: 'actions',
      render: (_, squad) => (
        <Button
          size="small"
          icon={<EditOutlined />}
          disabled={!writable}
          aria-label={t('Edit {name}', { name: squad.name })}
          onClick={() => setEditing(squad)}
        >
          {t('Edit')}
        </Button>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <LoadError what={t('routing presets')} error={presets.error} onRetry={presets.reload} />
      <Card
        title={t('Squads')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setEditing('new')}>
            {t('Create squad')}
          </Button>
        }
      >
        <Table<Squad>
          rowKey="id"
          columns={squadColumns}
          dataSource={squads.data ?? []}
          loading={squads.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {editing && (
        <SquadModal
          squad={editing === 'new' ? undefined : editing}
          presets={presets.data ?? []}
          users={users}
          hosts={hosts}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            squads.reload();
            users.reload(); // their squad_ids may have changed
          }}
        />
      )}
    </Flex>
  );
}
