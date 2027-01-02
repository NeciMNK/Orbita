// Billing page: the income and expense ledger with payments of clients, the recurring costs of
// servers, the free plan, all plans, the referral program, and webhooks for external billing systems.
//
// Data flow: each card loads its own resource and reloads it after a change. Money is
// entered in units with two decimals and sent as integer cents. Webhooks are shown only
// to those who may change them, because the API hides them from viewers.
import { CheckOutlined, PlusOutlined } from '@ant-design/icons';
import {
  App,
  Button,
  Card,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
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
  createLedgerEntry,
  createPlan,
  deletePlan,
  errorMessage,
  getLedger,
  listPlans,
  listSpeedTiers,
  listUsers,
} from '../api/client';
import type {
  LedgerEntry,
  LedgerKind,
  Plan,
  SpeedTier,
} from '../api/client';
import { ClientPaymentModal } from '../components/ClientPaymentModal';
import { DeleteButton } from '../components/DeleteButton';
import { FreePlanCard } from '../components/FreePlanCard';
import { HosterConnectorsCard } from '../components/HosterConnectorsCard';
import { LoadError } from '../components/LoadError';
import { ReferralCard } from '../components/ReferralCard';
import { ServerCostsCard } from '../components/ServerCostsCard';
import { WebhooksCard } from '../components/WebhooksCard';
import { formatBytes, formatMoney, toCents } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { currencyRules, nameRules, upperCase } from '../validation';

// Limits enforced by the API.
const MAX_AMOUNT = 1_000_000_000;
const MAX_DAYS = 3650;
const MAX_NOTE_LENGTH = 500;

const DEFAULT_PAID_DAYS = 30;

const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

interface PlanForm {
  name: string;
  is_free_plan: boolean;
  price?: number;
  currency: string;
  /** Absent for a free plan, which is always perpetual. */
  duration_days?: number;
  traffic_limit_gib?: number | null;
  speed_tier_id?: string;
}

interface PlanModalProps {
  tiers: SpeedTier[];
  onClose: () => void;
  onCreated: () => void;
}

function PlanModal({ tiers, onClose, onCreated }: PlanModalProps) {
  const { t } = useI18n();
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
        duration_days: values.is_free_plan ? 0 : (values.duration_days ?? DEFAULT_PAID_DAYS), // 0 means perpetual
        traffic_limit_bytes: Math.round((values.traffic_limit_gib ?? 0) * GIB),
        speed_tier_id: values.speed_tier_id ?? '',
        is_free_plan: values.is_free_plan,
      });
      message.success(t('Created {name}', { name: values.name }));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Add plan')}
      okText={t('Add')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<PlanForm>
        form={form}
        layout="vertical"
        initialValues={{ is_free_plan: false, duration_days: DEFAULT_PAID_DAYS, traffic_limit_gib: 0 }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="is_free_plan"
          label={t('Free plan')}
          valuePropName="checked"
          extra={t('The Telegram bot issues the oldest free plan, once per Telegram account')}
        >
          <Switch />
        </Form.Item>
        {!free && (
          <Form.Item name="price" label={t('Price')} rules={[{ required: true, message: t('Price is required') }]}>
            <InputNumber min={0} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
          </Form.Item>
        )}
        <Form.Item name="currency" label={t('Currency')} normalize={upperCase} rules={currencyRules(t)}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        {!free && (
          <Form.Item
            name="duration_days"
            label={t('Duration (days)')}
            rules={[{ required: true, message: t('Duration is required') }]}
          >
            <InputNumber min={1} max={MAX_DAYS} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        )}
        <Form.Item name="traffic_limit_gib" label={t('Traffic limit (GiB)')} extra={t('0 means unlimited')}>
          <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="speed_tier_id" label={t('Speed tier')}>
          <Select allowClear placeholder={t('None')} options={tiers.map(({ id, name }) => ({ value: id, label: name }))} />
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
  const { t } = useI18n();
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
      message.success(t('Entry added'));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Add ledger entry')}
      okText={t('Add')}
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
        <Form.Item name="kind" label={t('Kind')}>
          <Radio.Group
            options={[
              { value: 'income', label: t('Income') },
              { value: 'expense', label: t('Expense') },
            ]}
          />
        </Form.Item>
        <Form.Item name="user_id" label={t('User')} extra={t('Income from a user sends the payment.succeeded webhook')}>
          <Select allowClear placeholder={t('None')} options={users} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Form.Item name="plan_id" label={t('Plan')}>
          <Select
            allowClear
            placeholder={t('None')}
            options={plans.map(({ id, name }) => ({ value: id, label: name }))}
            onChange={applyPlan}
          />
        </Form.Item>
        <Form.Item name="amount" label={t('Amount')} rules={[{ required: true, message: t('Amount is required') }]}>
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="currency" label={t('Currency')} normalize={upperCase} rules={currencyRules(t)}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        <Form.Item name="note" label={t('Note')}>
          <Input autoComplete="off" maxLength={MAX_NOTE_LENGTH} />
        </Form.Item>
        <Typography.Text type="secondary">
          {t('Entries cannot be changed later, and they do not extend the user.')}
        </Typography.Text>
      </Form>
    </Modal>
  );
}

export function LedgerPage() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const plans = useApi(listPlans);
  const ledger = useApi(getLedger);
  const users = useApi(listUsers);
  const tiers = useApi(listSpeedTiers);
  const [addingPlan, setAddingPlan] = useState(false);
  const [addingEntry, setAddingEntry] = useState(false);
  const [confirmingPayment, setConfirmingPayment] = useState(false);
  // Raised by everything that can grant a referral reward.
  const [referralRevision, setReferralRevision] = useState(0);
  // A sync can move the next payment of a server, so the card above has to load again.
  const [costRevision, setCostRevision] = useState(0);

  const monthlyServers = (currency: string) =>
    ledger.data?.monthly_server_costs.find((item) => item.currency === currency)?.monthly_cents ?? 0;

  const removePlan = async (plan: Plan) => {
    try {
      await deletePlan(plan.id);
      message.success(t('Deleted {name}', { name: plan.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    plans.reload();
  };

  const planColumns: TableProps<Plan>['columns'] = [
    {
      title: t('Name'),
      dataIndex: 'name',
      render: (name: string, plan) => (
        <>
          {name} {plan.is_free_plan && <Tag color="blue">{t('Free')}</Tag>}
        </>
      ),
    },
    { title: t('Price'), key: 'price', render: (_, plan) => formatMoney(plan.price_cents, plan.currency) },
    { title: t('Duration'), dataIndex: 'duration_days', render: (days: number) => (days === 0 ? t('Perpetual') : t('{days}d', { days })) },
    {
      title: t('Traffic'),
      dataIndex: 'traffic_limit_bytes',
      render: (bytes: number) => (bytes > 0 ? formatBytes(bytes) : t('unlimited')),
    },
    {
      title: t('Speed tier'),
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
          description={t('Users and ledger entries stay as they are.')}
          disabled={!writable}
          onConfirm={() => removePlan(plan)}
        />
      ),
    },
  ];

  const entryColumns: TableProps<LedgerEntry>['columns'] = [
    { title: t('Date'), dataIndex: 'created_at', render: (time: string) => new Date(time).toLocaleString(locale) },
    {
      title: t('Kind'),
      dataIndex: 'kind',
      render: (kind: LedgerKind) => <Tag color={kind === 'income' ? 'success' : 'error'}>{t(kind)}</Tag>,
    },
    {
      title: t('Amount'),
      key: 'amount',
      render: (_, entry) => (
        <>
          {formatMoney(entry.amount_cents, entry.currency)}
          {entry.gross_amount_cents !== undefined && entry.gross_amount_cents > entry.amount_cents && (
            <>
              <br />
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {t('client paid {amount}', { amount: formatMoney(entry.gross_amount_cents, entry.currency) })}
              </Typography.Text>
            </>
          )}
        </>
      ),
    },
    {
      title: t('User'),
      dataIndex: 'user_id',
      render: (id: string) => (id ? (users.data?.find((user) => user.id === id)?.username ?? id) : '—'),
    },
    {
      title: t('Plan'),
      dataIndex: 'plan_id',
      // The plan may have been deleted since.
      render: (id: string) => (id ? (plans.data?.find((plan) => plan.id === id)?.name ?? t('deleted plan')) : '—'),
    },
    { title: t('Note'), dataIndex: 'note' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the ledger')} error={ledger.error} onRetry={ledger.reload} />
      <LoadError what={t('plans')} error={plans.error} onRetry={plans.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('speed tiers')} error={tiers.error} onRetry={tiers.reload} />
      <Card
        title={t('Income and expenses')}
        extra={
          <Flex wrap gap="small">
            <Button icon={<PlusOutlined />} disabled={!writable} onClick={() => setAddingEntry(true)}>
              {t('Add entry')}
            </Button>
            <Button type="primary" icon={<CheckOutlined />} disabled={!writable} onClick={() => setConfirmingPayment(true)}>
              {t('Confirm client payment')}
            </Button>
          </Flex>
        }
      >
        <Flex vertical gap="middle">
          {ledger.data?.totals.map((total) => (
            <Flex key={total.currency} wrap gap="large">
              <Statistic title={t('Income ({currency})', { currency: total.currency })} value={total.income_cents / 100} precision={2} />
              <Statistic title={t('Expenses ({currency})', { currency: total.currency })} value={total.expense_cents / 100} precision={2} />
              <Statistic title={t('Net ({currency})', { currency: total.currency })} value={total.net_cents / 100} precision={2} />
              {monthlyServers(total.currency) > 0 && (
                <Statistic
                  title={t('Servers & domains per month ({currency})', { currency: total.currency })}
                  value={monthlyServers(total.currency) / 100}
                  precision={2}
                />
              )}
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
      <ServerCostsCard key={costRevision} writable={writable} onChanged={ledger.reload} />
      <HosterConnectorsCard
        writable={writable}
        onSynced={() => {
          ledger.reload();
          setCostRevision((n) => n + 1);
        }}
      />
      <FreePlanCard
        plans={plans}
        tiers={tiers.data ?? []}
        onChanged={() => {
          ledger.reload();
          users.reload();
          setReferralRevision((n) => n + 1);
        }}
      />
      <Card
        id="plans"
        title={t('Plans')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setAddingPlan(true)}>
            {t('Add plan')}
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
      {writable && <ReferralCard revision={referralRevision} />}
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
      {confirmingPayment && (
        <ClientPaymentModal
          plans={plans.data ?? []}
          users={users.data ?? []}
          onClose={() => setConfirmingPayment(false)}
          onConfirmed={() => {
            setConfirmingPayment(false);
            ledger.reload();
            users.reload();
            setReferralRevision((n) => n + 1);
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
