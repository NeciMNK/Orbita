// Server and domain expenses on the billing page: what each one costs per month, which discounts longer
// terms get, and when the next payment is due.
//
// Data flow: the card loads the servers itself and reloads them after a change. The ledger shows
// payments and monthly totals too, so onChanged lets the page reload it. Dates are plain YYYY-MM-DD
// strings in both directions and must not pass through a time zone.
import { DollarOutlined, EditOutlined, MinusCircleOutlined, PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Form, Input, InputNumber, Modal, Select, Statistic, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createServerCost,
  deleteServerCost,
  errorMessage,
  listNodes,
  listServerCosts,
  payServerCost,
  updateServerCost,
} from '../api/client';
import type { ServerCost, TermDiscount } from '../api/client';
import { formatDate, formatMoney, localToday, toCents } from '../format';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { currencyRules, nameRules, upperCase } from '../validation';
import { DeleteButton } from './DeleteButton';
import { LoadError } from './LoadError';

// Limits of the API.
const MAX_AMOUNT = 1_000_000_000;
const MAX_TERM_MONTHS = 120;
const MAX_DISCOUNTS = 12;
const MAX_DISCOUNT_PCT = 99;

// Registrars sell whole years, so these terms are one click away when paying for a domain.
const DOMAIN_TERMS = [12, 24, 36, 48, 60];

/** Suggested for a new server. Domains start without discounts, which registrars rarely give. */
const SERVER_DISCOUNTS: TermDiscount[] = [
  { min_months: 3, discount_pct: 5 },
  { min_months: 6, discount_pct: 10 },
  { min_months: 12, discount_pct: 20 },
];

/** The price of a term. It mirrors QuoteTerm of internal/billing, which has the last word. */
function quoteTerm(server: ServerCost, months: number) {
  const gross = server.monthly_cost_cents * months;
  const discount = Math.max(0, ...server.term_discounts.filter((d) => months >= d.min_months).map((d) => d.discount_pct));
  return { gross, discount, final: Math.floor((gross * (100 - discount) + 50) / 100) };
}

interface ServerForm {
  kind: ServerCost['kind'];
  name: string;
  node_id?: string;
  /** Only shown for domains; servers are always priced per month. */
  cost_period?: 'month' | 'year';
  cost: number;
  currency: string;
  billing_day: number;
  next_payment_date?: string;
  paid_through?: string;
  term_discounts?: TermDiscount[];
}

interface ServerModalProps {
  /** Absent for a new server. */
  server?: ServerCost;
  nodes: { value: string; label: string }[];
  onClose: () => void;
  onSaved: () => void;
}

function ServerModal({ server, nodes, onClose, onSaved }: ServerModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<ServerForm>();
  const [saving, setSaving] = useState(false);
  const isDomain = (Form.useWatch('kind', form) ?? server?.kind) === 'domain';
  const yearly = Form.useWatch('cost_period', form) === 'year' && isDomain;

  const submit = async ({ cost, cost_period, ...values }: ServerForm) => {
    const body = {
      ...values,
      node_id: values.node_id ?? '',
      // The API keeps monthly costs only, which makes the monthly totals comparable.
      monthly_cost_cents: cost_period === 'year' ? Math.round(toCents(cost) / 12) : toCents(cost),
      next_payment_date: values.next_payment_date ?? '',
      paid_through: values.paid_through ?? '',
      term_discounts: values.term_discounts ?? [],
    };
    setSaving(true);
    try {
      await (server ? updateServerCost(server.id, body) : createServerCost(body));
      message.success(t('Saved {name}', { name: values.name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={server ? t('Edit {name}', { name: server.name }) : t('Add server or domain')}
      okText={server ? t('Save') : t('Add')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<ServerForm>
        form={form}
        layout="vertical"
        initialValues={
          server
            ? { ...server, node_id: server.node_id || undefined, cost_period: 'month', cost: server.monthly_cost_cents / 100 }
            : {
                kind: 'server',
                cost_period: 'year',
                billing_day: Number(localToday().slice(8)),
                term_discounts: SERVER_DISCOUNTS,
              }
        }
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="kind" label={t('Type')}>
          <Select<ServerCost['kind']>
            options={[
              { value: 'server', label: t('Server') },
              { value: 'domain', label: t('Domain') },
            ]}
            onChange={(kind) => {
              // The suggested discounts of servers would make the price of a new domain wrong.
              if (!server) form.setFieldValue('term_discounts', kind === 'domain' ? [] : SERVER_DISCOUNTS);
            }}
          />
        </Form.Item>
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        {isDomain ? (
          <Form.Item name="cost_period" label={t('Price period')}>
            <Select
              options={[
                { value: 'year', label: t('Cost per year') },
                { value: 'month', label: t('Cost per month') },
              ]}
            />
          </Form.Item>
        ) : (
          <Form.Item name="node_id" label={t('Linked node')}>
            <Select allowClear placeholder={t('None')} options={nodes} showSearch={{ optionFilterProp: 'label' }} />
          </Form.Item>
        )}
        <Form.Item
          name="cost"
          label={yearly ? t('Cost per year') : t('Cost per month')}
          extra={
            yearly
              ? t('Stored as a monthly cost rounded to the cent. The exact amount can be entered when paying.')
              : t('Without any discount')
          }
          rules={[{ required: true, message: t('Amount is required') }]}
        >
          <InputNumber min={yearly ? 0.12 : 0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="currency" label={t('Currency')} normalize={upperCase} rules={currencyRules(t)}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        <Form.Item
          name="billing_day"
          label={t('Billing day')}
          extra={t('Shorter months use their last day')}
          rules={[{ required: true, message: t('Billing day is required') }]}
        >
          <InputNumber min={1} max={31} precision={0} style={{ width: '100%' }} />
        </Form.Item>
        {/* Native inputs: the DatePicker needs dayjs, which is no dependency of this project. */}
        <Form.Item name="next_payment_date" label={t('Next payment')} extra={t('Empty means the next billing day')}>
          <Input type="date" />
        </Form.Item>
        <Form.Item name="paid_through" label={t('Paid through')} extra={t('Empty if it was never paid')}>
          <Input type="date" />
        </Form.Item>
        <Form.Item label={t('Discounts for longer terms')}>
          <Form.List name="term_discounts">
            {(fields, { add, remove }) => (
              <Flex vertical gap="small">
                {fields.map(({ key, name }) => (
                  <Flex key={key} gap="small" align="baseline">
                    <Form.Item
                      name={[name, 'min_months']}
                      noStyle
                      rules={[{ required: true, message: t('Enter the months and the discount') }]}
                    >
                      <InputNumber min={1} max={MAX_TERM_MONTHS} precision={0} prefix={t('from')} suffix={t('mo.')} />
                    </Form.Item>
                    <Form.Item
                      name={[name, 'discount_pct']}
                      noStyle
                      rules={[{ required: true, message: t('Enter the months and the discount') }]}
                    >
                      <InputNumber min={1} max={MAX_DISCOUNT_PCT} precision={0} suffix="%" />
                    </Form.Item>
                    <Button
                      type="text"
                      icon={<MinusCircleOutlined />}
                      aria-label={t('Remove the discount')}
                      onClick={() => remove(name)}
                    />
                  </Flex>
                ))}
                <Button type="dashed" icon={<PlusOutlined />} disabled={fields.length >= MAX_DISCOUNTS} onClick={() => add()}>
                  {t('Add discount')}
                </Button>
              </Flex>
            )}
          </Form.List>
        </Form.Item>
      </Form>
    </Modal>
  );
}

interface PayForm {
  payment_date: string;
  months: number;
  /** Empty means the calculated amount. */
  paid_amount?: number | null;
  note?: string;
}

interface PayModalProps {
  server: ServerCost;
  onClose: () => void;
  onPaid: () => void;
}

function PayModal({ server, onClose, onPaid }: PayModalProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<PayForm>();
  const [saving, setSaving] = useState(false);
  const isDomain = server.kind === 'domain';
  const initial: PayForm = { payment_date: localToday(), months: server.last_term_months || (isDomain ? 12 : 1) };
  const months = Form.useWatch('months', form) ?? initial.months;
  const quote = quoteTerm(server, months);
  const presets = [...new Set([...(isDomain ? DOMAIN_TERMS : []), ...server.term_discounts.map((d) => d.min_months)])]
    .sort((a, b) => a - b)
    .map((term) => ({ term, discount: quoteTerm(server, term).discount }));

  const submit = async (values: PayForm) => {
    setSaving(true);
    try {
      const { server: paid } = await payServerCost(server.id, {
        months: values.months,
        payment_date: values.payment_date,
        paid_amount_cents: values.paid_amount == null ? undefined : toCents(values.paid_amount),
        note:
          values.note ||
          t(isDomain ? 'Domain {name}: {months} mo.' : 'Server {name}: {months} mo.', { name: server.name, months: values.months }),
      });
      message.success(t('{name} is paid through {date}', { name: paid.name, date: formatDate(paid.paid_through, locale) }));
      onPaid();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Pay for {name}', { name: server.name })}
      okText={t('Record payment')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<PayForm> form={form} layout="vertical" initialValues={initial} onFinish={(values) => void submit(values)}>
        <Form.Item name="payment_date" label={t('Payment date')} rules={[{ required: true, message: t('Payment date is required') }]}>
          <Input type="date" max={localToday()} />
        </Form.Item>
        <Form.Item name="months" label={t('Term (months)')} rules={[{ required: true, message: t('Term is required') }]}>
          <InputNumber min={1} max={MAX_TERM_MONTHS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
        {presets.length > 0 && (
          <Flex wrap gap="small" style={{ marginBottom: 24 }}>
            {presets.map(({ term, discount }) => (
              <Button key={term} size="small" onClick={() => form.setFieldValue('months', term)}>
                {discount > 0
                  ? t('{months} mo.: −{percent}%', { months: term, percent: discount })
                  : t('{months} mo.', { months: term })}
              </Button>
            ))}
          </Flex>
        )}
        <Flex wrap gap="large" style={{ marginBottom: 24 }} aria-live="polite">
          <Statistic title={t('Without discount')} value={formatMoney(quote.gross, server.currency)} />
          <Statistic title={t('Discount')} value={`${quote.discount}%`} />
          <Statistic title={t('To pay')} value={formatMoney(quote.final, server.currency)} />
        </Flex>
        <Form.Item
          name="paid_amount"
          label={t('Amount actually paid ({currency})', { currency: server.currency })}
          extra={t('Leave empty to use the calculated amount')}
        >
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} placeholder={(quote.final / 100).toFixed(2)} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="note" label={t('Note')}>
          <Input autoComplete="off" maxLength={500} />
        </Form.Item>
        <Typography.Text type="secondary">{t('The payment is added to the expenses automatically.')}</Typography.Text>
      </Form>
    </Modal>
  );
}

interface ServerCostsCardProps {
  writable: boolean;
  /** Called after every change, because the ledger contains the payments and the monthly totals. */
  onChanged: () => void;
}

/** Shows the recurring costs of all servers and domains and lets operators change and pay them. */
export function ServerCostsCard({ writable, onChanged }: ServerCostsCardProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const costs = useApi(listServerCosts);
  const nodes = useApi(listNodes);
  const [editing, setEditing] = useState<ServerCost | 'new'>();
  const [paying, setPaying] = useState<ServerCost>();
  const today = localToday();

  const reload = () => {
    costs.reload();
    onChanged();
  };

  const removeServer = async (server: ServerCost) => {
    try {
      await deleteServerCost(server.id);
      message.success(t('Deleted {name}', { name: server.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    reload();
  };

  const columns: TableProps<ServerCost>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Type'),
      dataIndex: 'kind',
      render: (kind: ServerCost['kind']) =>
        kind === 'domain' ? <Tag color="purple">{t('Domain')}</Tag> : <Tag color="blue">{t('Server')}</Tag>,
    },
    {
      title: t('Node'),
      dataIndex: 'node_id',
      render: (id: string) => (id ? (nodes.data?.find((node) => node.id === id)?.name ?? id) : '—'),
    },
    { title: t('Cost per month'), key: 'cost', render: (_, server) => formatMoney(server.monthly_cost_cents, server.currency) },
    {
      title: t('Discounts'),
      dataIndex: 'term_discounts',
      render: (discounts: TermDiscount[]) =>
        discounts.length === 0
          ? '—'
          : discounts.map((d) => (
              <Tag key={d.min_months} color="green">
                {t('{months} mo.: −{percent}%', { months: d.min_months, percent: d.discount_pct })}
              </Tag>
            )),
    },
    { title: t('Billing day'), dataIndex: 'billing_day' },
    {
      title: t('Next payment'),
      dataIndex: 'next_payment_date',
      // Dates in this form sort like text.
      render: (date: string) => (
        <>
          {formatDate(date, locale)} {date < today && <Tag color="error">{t('overdue')}</Tag>}
        </>
      ),
    },
    {
      title: t('Paid through'),
      dataIndex: 'paid_through',
      render: (date: string, server) =>
        date ? (
          <>
            {formatDate(date, locale)}{' '}
            {server.last_term_months > 0 && (
              <Typography.Text type="secondary">{t('({months} mo.)', { months: server.last_term_months })}</Typography.Text>
            )}
          </>
        ) : (
          '—'
        ),
    },
    {
      title: '',
      key: 'actions',
      render: (_, server) => (
        <Flex gap="small">
          <Button size="small" icon={<DollarOutlined />} disabled={!writable} onClick={() => setPaying(server)}>
            {t('Pay')}
          </Button>
          <Button
            size="small"
            icon={<EditOutlined />}
            disabled={!writable}
            aria-label={t('Edit {name}', { name: server.name })}
            onClick={() => setEditing(server)}
          />
          <DeleteButton
            name={server.name}
            description={t('Payments that are already booked stay in the ledger.')}
            disabled={!writable}
            onConfirm={() => removeServer(server)}
          />
        </Flex>
      ),
    },
  ];

  return (
    <Card
      id="servers"
      title={t('Server & domain expenses')}
      extra={
        <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setEditing('new')}>
          {t('Add server or domain')}
        </Button>
      }
    >
      <Flex vertical gap="middle">
        <LoadError what={t('server & domain expenses')} error={costs.error} onRetry={costs.reload} />
        <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
        {(costs.data?.monthly_totals.length ?? 0) > 0 && (
          <Flex wrap gap="large">
            {costs.data?.monthly_totals.map((total) => (
              <Statistic
                key={total.currency}
                title={t('Per month ({currency})', { currency: total.currency })}
                value={total.monthly_cents / 100}
                precision={2}
              />
            ))}
          </Flex>
        )}
        <Table<ServerCost>
          rowKey="id"
          columns={columns}
          dataSource={costs.data?.servers ?? []}
          loading={costs.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Flex>
      {editing && (
        <ServerModal
          server={editing === 'new' ? undefined : editing}
          nodes={(nodes.data ?? []).map(({ id, name }) => ({ value: id, label: name }))}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            reload();
          }}
        />
      )}
      {paying && (
        <PayModal
          server={paying}
          onClose={() => setPaying(undefined)}
          onPaid={() => {
            setPaying(undefined);
            reload();
          }}
        />
      )}
    </Card>
  );
}
