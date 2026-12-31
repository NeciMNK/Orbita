// Billing page: plans, the income and expense ledger, and webhooks for external billing
// systems.
//
// Data flow: each card loads its own resource and reloads it after a change. Money is
// entered in units with two decimals and sent as integer cents. Webhooks are shown only
// to those who may change them, because the API hides them from viewers.
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Card,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Radio,
  Select,
  Statistic,
  Switch,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  WEBHOOK_EVENTS,
  createLedgerEntry,
  createPlan,
  createWebhook,
  deletePlan,
  deleteWebhook,
  errorMessage,
  getLedger,
  listPlans,
  listSpeedTiers,
  listUsers,
  listWebhooks,
} from '../api/client';
import type {
  CreateWebhookRequest,
  CreatedWebhook,
  LedgerEntry,
  LedgerKind,
  Plan,
  SpeedTier,
  Webhook,
  WebhookEvent,
} from '../api/client';
import { LoadError } from '../components/LoadError';
import { formatBytes, formatMoney } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { httpsLinkRule, nameRules, textRule } from '../validation';

// Limits enforced by the API.
const MAX_AMOUNT = 1_000_000_000;
const MAX_DAYS = 3650;
const MAX_NOTE_LENGTH = 500;
const MIN_SECRET_LENGTH = 16;

const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

const currencyRules = [
  { required: true, message: 'Currency is required' },
  textRule((text) => /^[A-Z]{3}$/.test(text), 'Use a three-letter code such as EUR'),
];

/** Upper-cases while typing, as the API accepts only that form. */
function upperCase(value: unknown): unknown {
  return typeof value === 'string' ? value.toUpperCase() : value;
}

/** Rounds, because 19.99 * 100 is not an integer in floating point. */
function toCents(amount: number): number {
  return Math.round(amount * 100);
}

interface DeleteButtonProps {
  name: string;
  description?: string;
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

interface PlanForm {
  name: string;
  is_free_plan: boolean;
  price?: number;
  currency: string;
  duration_days: number;
  traffic_limit_gib?: number | null;
  speed_tier_id?: string;
}

interface PlanModalProps {
  tiers: SpeedTier[];
  onClose: () => void;
  onCreated: () => void;
}

function PlanModal({ tiers, onClose, onCreated }: PlanModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<PlanForm>();
  const [saving, setSaving] = useState(false);
  const free = Form.useWatch('is_free_plan', form) ?? false;

  const submit = async (values: PlanForm) => {
    setSaving(true);
    try {
      await createPlan({
        name: values.name,
        price_cents: values.is_free_plan ? 0 : toCents(values.price ?? 0),
        currency: values.currency,
        duration_days: values.duration_days,
        traffic_limit_bytes: Math.round((values.traffic_limit_gib ?? 0) * GIB),
        speed_tier_id: values.speed_tier_id ?? '',
        is_free_plan: values.is_free_plan,
      });
      message.success(`Created ${values.name}`);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Add plan"
      okText="Add"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<PlanForm>
        form={form}
        layout="vertical"
        initialValues={{ is_free_plan: false, duration_days: 30, traffic_limit_gib: 0 }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="is_free_plan"
          label="Free plan"
          valuePropName="checked"
          extra="The Telegram bot issues the oldest free plan, once per Telegram account"
        >
          <Switch />
        </Form.Item>
        {!free && (
          <Form.Item name="price" label="Price" rules={[{ required: true, message: 'Price is required' }]}>
            <InputNumber min={0} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
          </Form.Item>
        )}
        <Form.Item name="currency" label="Currency" normalize={upperCase} rules={currencyRules}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        <Form.Item
          name="duration_days"
          label="Duration (days)"
          rules={[{ required: true, message: 'Duration is required' }]}
        >
          <InputNumber min={1} max={MAX_DAYS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="traffic_limit_gib" label="Traffic limit (GiB)" extra="0 means unlimited">
          <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="speed_tier_id" label="Speed tier">
          <Select allowClear placeholder="None" options={tiers.map(({ id, name }) => ({ value: id, label: name }))} />
        </Form.Item>
      </Form>
    </Modal>
  );
}

interface EntryForm {
  kind: LedgerKind;
  amount: number;
  currency: string;
  user_id?: string;
  plan_id?: string;
  note?: string;
}

interface EntryModalProps {
  plans: Plan[];
  users: { value: string; label: string }[];
  onClose: () => void;
  onCreated: () => void;
}

function EntryModal({ plans, users, onClose, onCreated }: EntryModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<EntryForm>();
  const [saving, setSaving] = useState(false);

  // Fills in the price as a suggestion; a discount can still be entered.
  const applyPlan = (id: string | undefined) => {
    const plan = plans.find((item) => item.id === id);
    if (plan && plan.price_cents > 0) {
      form.setFieldsValue({ amount: plan.price_cents / 100, currency: plan.currency });
    }
  };

  const submit = async ({ amount, ...values }: EntryForm) => {
    setSaving(true);
    try {
      await createLedgerEntry({ ...values, amount_cents: toCents(amount) });
      message.success('Entry added');
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Add ledger entry"
      okText="Add"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<EntryForm>
        form={form}
        layout="vertical"
        initialValues={{ kind: 'income' }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="kind" label="Kind">
          <Radio.Group
            options={[
              { value: 'income', label: 'Income' },
              { value: 'expense', label: 'Expense' },
            ]}
          />
        </Form.Item>
        <Form.Item name="user_id" label="User" extra="Income from a user sends the payment.succeeded webhook">
          <Select allowClear placeholder="None" options={users} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Form.Item name="plan_id" label="Plan">
          <Select
            allowClear
            placeholder="None"
            options={plans.map(({ id, name }) => ({ value: id, label: name }))}
            onChange={applyPlan}
          />
        </Form.Item>
        <Form.Item name="amount" label="Amount" rules={[{ required: true, message: 'Amount is required' }]}>
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="currency" label="Currency" normalize={upperCase} rules={currencyRules}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        <Form.Item name="note" label="Note">
          <Input autoComplete="off" maxLength={MAX_NOTE_LENGTH} />
        </Form.Item>
        <Typography.Text type="secondary">
          Entries cannot be changed later, and they do not extend the user.
        </Typography.Text>
      </Form>
    </Modal>
  );
}

interface WebhookModalProps {
  onClose: () => void;
  onCreated: (webhook: CreatedWebhook) => void;
}

function WebhookModal({ onClose, onCreated }: WebhookModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateWebhookRequest>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: CreateWebhookRequest) => {
    setSaving(true);
    try {
      onCreated(await createWebhook(values));
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Add webhook"
      okText="Add"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateWebhookRequest> form={form} layout="vertical" onFinish={(values) => void submit(values)}>
        <Form.Item
          name="url"
          label="URL"
          extra="Public https:// address. Internal addresses are refused."
          rules={[{ required: true, message: 'URL is required' }, httpsLinkRule]}
        >
          <Input autoFocus autoComplete="off" placeholder="https://billing.example.com/hooks/orbita" />
        </Form.Item>
        <Form.Item name="events" label="Events" rules={[{ required: true, message: 'Select at least one event' }]}>
          <Select mode="multiple" options={WEBHOOK_EVENTS.map((event) => ({ value: event, label: event }))} />
        </Form.Item>
        <Form.Item
          name="secret"
          label="Secret"
          extra="Leave empty to generate one"
          rules={[textRule((text) => text.length >= MIN_SECRET_LENGTH, `Use at least ${MIN_SECRET_LENGTH} characters`)]}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
      </Form>
    </Modal>
  );
}

/** Shows the secret of a new webhook. This is the only time it is available. */
function SecretModal({ webhook, onClose }: { webhook: CreatedWebhook; onClose: () => void }) {
  return (
    <Modal
      open
      title="Webhook added"
      onCancel={onClose}
      // A stray click must not hide the secret before it was copied.
      maskClosable={false}
      footer={
        <Button type="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <Flex vertical gap="middle">
        <Alert type="warning" showIcon title="Copy the secret now. It is not shown again." />
        <Typography.Paragraph code copyable style={{ marginBottom: 0 }}>
          {webhook.secret}
        </Typography.Paragraph>
        <span>
          The receiver must compare the header <code>X-Orbita-Signature</code> with <code>sha256=</code> and the
          hexadecimal HMAC-SHA256 of the header <code>X-Orbita-Timestamp</code>, a dot and the request body.
        </span>
      </Flex>
    </Modal>
  );
}

/** Mounted only for admins who may write; the API answers others with 403. */
function WebhooksCard() {
  const { message } = App.useApp();
  const webhooks = useApi(listWebhooks);
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<CreatedWebhook | null>(null);

  const remove = async (webhook: Webhook) => {
    try {
      await deleteWebhook(webhook.id);
      message.success('Webhook deleted');
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted it already.
    webhooks.reload();
  };

  const columns: TableProps<Webhook>['columns'] = [
    { title: 'URL', dataIndex: 'url' },
    {
      title: 'Events',
      dataIndex: 'events',
      render: (events: WebhookEvent[]) => (
        <Flex wrap gap={4}>
          {events.map((event) => (
            <Tag key={event}>{event}</Tag>
          ))}
        </Flex>
      ),
    },
    {
      title: '',
      key: 'actions',
      render: (_, webhook) => (
        <DeleteButton
          name="this webhook"
          description="Queued events are dropped."
          disabled={false}
          onConfirm={() => remove(webhook)}
        />
      ),
    },
  ];

  return (
    <>
      <LoadError what="webhooks" error={webhooks.error} onRetry={webhooks.reload} />
      <Card
        title="Webhooks"
        extra={
          <Button type="primary" icon={<PlusOutlined />} onClick={() => setCreating(true)}>
            Add webhook
          </Button>
        }
      >
        <Table<Webhook>
          rowKey="id"
          columns={columns}
          dataSource={webhooks.data ?? []}
          loading={webhooks.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {creating && (
        <WebhookModal
          onClose={() => setCreating(false)}
          onCreated={(webhook) => {
            setCreating(false);
            setCreated(webhook);
            webhooks.reload();
          }}
        />
      )}
      {created && <SecretModal webhook={created} onClose={() => setCreated(null)} />}
    </>
  );
}

export function LedgerPage() {
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const plans = useApi(listPlans);
  const ledger = useApi(getLedger);
  const users = useApi(listUsers);
  const tiers = useApi(listSpeedTiers);
  const [addingPlan, setAddingPlan] = useState(false);
  const [addingEntry, setAddingEntry] = useState(false);

  const removePlan = async (plan: Plan) => {
    try {
      await deletePlan(plan.id);
      message.success(`Deleted ${plan.name}`);
    } catch (error) {
      message.error(errorMessage(error));
    }
    plans.reload();
  };

  const planColumns: TableProps<Plan>['columns'] = [
    {
      title: 'Name',
      dataIndex: 'name',
      render: (name: string, plan) => (
        <>
          {name} {plan.is_free_plan && <Tag color="blue">Free</Tag>}
        </>
      ),
    },
    { title: 'Price', key: 'price', render: (_, plan) => formatMoney(plan.price_cents, plan.currency) },
    { title: 'Duration', dataIndex: 'duration_days', render: (days: number) => `${days}d` },
    {
      title: 'Traffic',
      dataIndex: 'traffic_limit_bytes',
      render: (bytes: number) => (bytes > 0 ? formatBytes(bytes) : 'unlimited'),
    },
    {
      title: 'Speed tier',
      dataIndex: 'speed_tier_id',
      // Falls back to the ID, so that the plan stays readable if the tiers failed to load.
      render: (id: string) => (id ? (tiers.data?.find((tier) => tier.id === id)?.name ?? id) : '—'),
    },
    {
      title: '',
      key: 'actions',
      render: (_, plan) => (
        <DeleteButton
          name={plan.name}
          description="Users and ledger entries stay as they are."
          disabled={!writable}
          onConfirm={() => removePlan(plan)}
        />
      ),
    },
  ];

  const entryColumns: TableProps<LedgerEntry>['columns'] = [
    { title: 'Date', dataIndex: 'created_at', render: (time: string) => new Date(time).toLocaleString() },
    {
      title: 'Kind',
      dataIndex: 'kind',
      render: (kind: LedgerKind) => <Tag color={kind === 'income' ? 'success' : 'error'}>{kind}</Tag>,
    },
    { title: 'Amount', key: 'amount', render: (_, entry) => formatMoney(entry.amount_cents, entry.currency) },
    {
      title: 'User',
      dataIndex: 'user_id',
      render: (id: string) => (id ? (users.data?.find((user) => user.id === id)?.username ?? id) : '—'),
    },
    {
      title: 'Plan',
      dataIndex: 'plan_id',
      // The plan may have been deleted since.
      render: (id: string) => (id ? (plans.data?.find((plan) => plan.id === id)?.name ?? 'deleted plan') : '—'),
    },
    { title: 'Note', dataIndex: 'note' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="the ledger" error={ledger.error} onRetry={ledger.reload} />
      <LoadError what="plans" error={plans.error} onRetry={plans.reload} />
      <LoadError what="users" error={users.error} onRetry={users.reload} />
      <LoadError what="speed tiers" error={tiers.error} onRetry={tiers.reload} />
      <Card
        title="Income and expenses"
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setAddingEntry(true)}>
            Add entry
          </Button>
        }
      >
        <Flex vertical gap="middle">
          {ledger.data?.totals.map((total) => (
            <Flex key={total.currency} wrap gap="large">
              <Statistic title={`Income (${total.currency})`} value={total.income_cents / 100} precision={2} />
              <Statistic title={`Expenses (${total.currency})`} value={total.expense_cents / 100} precision={2} />
              <Statistic title={`Net (${total.currency})`} value={total.net_cents / 100} precision={2} />
            </Flex>
          ))}
          <Table<LedgerEntry>
            rowKey="id"
            columns={entryColumns}
            dataSource={ledger.data?.entries ?? []}
            loading={ledger.loading}
            scroll={{ x: 'max-content' }}
          />
        </Flex>
      </Card>
      <Card
        title="Plans"
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setAddingPlan(true)}>
            Add plan
          </Button>
        }
      >
        <Table<Plan>
          rowKey="id"
          columns={planColumns}
          dataSource={plans.data ?? []}
          loading={plans.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {writable && <WebhooksCard />}
      {addingPlan && (
        <PlanModal
          tiers={tiers.data ?? []}
          onClose={() => setAddingPlan(false)}
          onCreated={() => {
            setAddingPlan(false);
            plans.reload();
          }}
        />
      )}
      {addingEntry && (
        <EntryModal
          plans={plans.data ?? []}
          users={(users.data ?? []).map(({ id, username }) => ({ value: id, label: username }))}
          onClose={() => setAddingEntry(false)}
          onCreated={() => {
            setAddingEntry(false);
            ledger.reload();
          }}
        />
      )}
    </Flex>
  );
}
