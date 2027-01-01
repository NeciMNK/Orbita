// Anti-bot protection of the free plan: what a new Telegram user must do to get it, the open
// requests, and the confirmation of paid deposits.
//
// Data flow: the gate belongs to the billing settings, which FreePlanCard loads and shares with its
// other controls. Requests are created by the Telegram bot and decided here. The API issues the plan
// and keeps a deposit as credit, which the first paid purchase uses up.
import { Alert, App, Button, Col, Flex, Form, Input, InputNumber, Modal, Popconfirm, Row, Select, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  approveFreeRequest,
  confirmFreeDeposit,
  errorMessage,
  getBillingSettings,
  listFreeRequests,
  rejectFreeRequest,
  updateBillingSettings,
} from '../api/client';
import type { BillingSettings, FreePlanGate as Gate, FreePlanRequest, FreeRequestStatus } from '../api/client';
import { formatMoney, toCents } from '../format';
import type { ApiState } from '../hooks/useApi';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { newReference } from '../reference';
import { currencyRules, upperCase } from '../validation';
import { LoadError } from './LoadError';

const MAX_AMOUNT = 1_000_000_000; // limit of the API
const POLL_MS = 30_000; // requests arrive from Telegram while the page is open

const GATES: { value: Gate; label: MessageKey }[] = [
  { value: 'none', label: 'No protection' },
  { value: 'admin_approval', label: 'Admin approval' },
  { value: 'deposit', label: 'Verification deposit' },
  { value: 'either', label: 'Approval or deposit' },
];

const STATUS: Record<FreeRequestStatus, { color: string; label: MessageKey }> = {
  pending: { color: 'gold', label: 'Pending' },
  approved: { color: 'green', label: 'Approved' },
  rejected: { color: 'red', label: 'Rejected' },
};

const takesDeposit = (gate: Gate | undefined) => gate === 'deposit' || gate === 'either';
const takesRequests = (gate: Gate | undefined) => gate === 'admin_approval' || gate === 'either';

interface GateForm {
  gate: Gate;
  /** Only present while the gate takes a deposit. */
  deposit?: number;
  currency?: string;
}

function GateSettings({ settings, writable, onSaved }: { settings: BillingSettings; writable: boolean; onSaved: (settings: BillingSettings) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<GateForm>();
  const [saving, setSaving] = useState(false);
  const gate = Form.useWatch('gate', form) ?? settings.free_plan_gate;

  const save = async (values: GateForm) => {
    setSaving(true);
    try {
      // Read again, because the request also replaces the other billing settings.
      const current = await getBillingSettings();
      onSaved(
        await updateBillingSettings({
          ...current,
          free_plan_gate: values.gate,
          free_plan_deposit_cents: values.deposit == null ? current.free_plan_deposit_cents : toCents(values.deposit),
          free_plan_deposit_currency: values.currency ?? current.free_plan_deposit_currency,
        }),
      );
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<GateForm>
      form={form}
      layout="vertical"
      disabled={!writable || saving}
      initialValues={{
        gate: settings.free_plan_gate,
        deposit: settings.free_plan_deposit_cents > 0 ? settings.free_plan_deposit_cents / 100 : 5,
        currency: settings.free_plan_deposit_currency || 'RUB',
      }}
      onFinish={(values) => void save(values)}
    >
      <Row gutter={16}>
        <Col xs={24} md={8}>
          <Form.Item name="gate" label={t('How new users get the free plan')}>
            <Select options={GATES.map(({ value, label }) => ({ value, label: t(label) }))} />
          </Form.Item>
        </Col>
        {takesDeposit(gate) && (
          <>
            <Col xs={12} md={8}>
              <Form.Item
                name="deposit"
                label={t('Deposit amount')}
                extra={t('Deducted from the first paid purchase')}
                rules={[{ required: true, message: t('Amount is required') }]}
              >
                <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={8}>
              <Form.Item
                name="currency"
                label={t('Currency')}
                extra={t('Must be the currency of the paid plans')}
                normalize={upperCase}
                rules={currencyRules(t)}
              >
                <Input autoComplete="off" maxLength={3} />
              </Form.Item>
            </Col>
          </>
        )}
      </Row>
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save protection')}
      </Button>
    </Form>
  );
}

interface DepositForm {
  telegram_id: number;
  gross: number;
  net?: number | null;
  currency: string;
  note?: string;
}

interface DepositModalProps {
  settings: BillingSettings;
  /** Preset if the deposit is for a request. */
  telegramId?: number;
  onClose: () => void;
  onConfirmed: () => void;
}

function DepositModal({ settings, telegramId, onClose, onConfirmed }: DepositModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<DepositForm>();
  const [saving, setSaving] = useState(false);
  const [reference] = useState(newReference);

  const submit = async (values: DepositForm) => {
    setSaving(true);
    try {
      const { user } = await confirmFreeDeposit({
        external_ref: reference,
        telegram_id: values.telegram_id,
        amount_cents: toCents(values.gross),
        net_amount_cents: values.net == null ? undefined : toCents(values.net),
        currency: values.currency,
        note: values.note,
      });
      message.success(
        t('Deposit booked: {name} has a credit of {amount}', {
          name: user.username,
          amount: formatMoney(user.credit_cents, user.credit_currency ?? values.currency),
        }),
      );
      onConfirmed();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Confirm deposit')}
      okText={t('Confirm deposit')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<DepositForm>
        form={form}
        layout="vertical"
        initialValues={{
          telegram_id: telegramId,
          gross: settings.free_plan_deposit_cents > 0 ? settings.free_plan_deposit_cents / 100 : undefined,
          currency: settings.free_plan_deposit_currency,
        }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="telegram_id" label="Telegram ID" rules={[{ required: true, message: t('Enter the Telegram ID') }]}>
          <InputNumber min={1} max={Number.MAX_SAFE_INTEGER} precision={0} controls={false} disabled={telegramId != null} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="gross" label={t('Paid by client')} rules={[{ required: true, message: t('Amount is required') }]}>
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item
          name="net"
          label={t('Actually received (net)')}
          dependencies={['gross']}
          extra={t('Empty if there was no fee')}
          rules={[
            ({ getFieldValue }) => ({
              validator: async (_rule: unknown, value: unknown) => {
                if (typeof value === 'number' && value > (getFieldValue('gross') as number)) {
                  throw new Error(t('Must not exceed what the client paid'));
                }
              },
            }),
          ]}
        >
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="currency" label={t('Currency')} normalize={upperCase} rules={currencyRules(t)}>
          <Input autoComplete="off" maxLength={3} />
        </Form.Item>
        <Form.Item name="note" label={t('Note')}>
          <Input autoComplete="off" maxLength={500} />
        </Form.Item>
        <Typography.Text type="secondary">
          {t('Issues the free plan at once. The amount is booked as income and deducted from the first paid purchase.')}
        </Typography.Text>
      </Form>
    </Modal>
  );
}

interface FreePlanGateProps {
  billing: ApiState<BillingSettings>;
  writable: boolean;
  /** Called after an account was issued or a deposit was booked. */
  onChanged?: () => void;
}

/** The section "Anti-bot protection" of the free plan card. */
export function FreePlanGate({ billing, writable, onChanged }: FreePlanGateProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const requests = useApi(listFreeRequests, POLL_MS);
  const [deciding, setDeciding] = useState<string>();
  // null while the dialog is closed; without a Telegram ID, the admin enters one.
  const [deposit, setDeposit] = useState<{ telegramId?: number } | null>(null);
  const settings = billing.data;
  const gate = settings?.free_plan_gate;

  const decide = async (request: FreePlanRequest, approve: boolean) => {
    setDeciding(request.id);
    try {
      if (approve) {
        await approveFreeRequest(request.id);
        onChanged?.();
      } else {
        await rejectFreeRequest(request.id);
      }
      message.success(approve ? t('Request approved') : t('Request rejected'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setDeciding(undefined);
      requests.reload(); // also after a failure, as another admin may have decided
    }
  };

  const columns: TableProps<FreePlanRequest>['columns'] = [
    { title: 'Telegram ID', dataIndex: 'telegram_id' },
    { title: t('Telegram name'), dataIndex: 'note', render: (note: string) => note || '—' },
    { title: t('Created at'), dataIndex: 'created_at', render: (time: string) => new Date(time).toLocaleString(locale) },
    {
      title: t('Status'),
      dataIndex: 'status',
      render: (status: FreeRequestStatus) => <Tag color={STATUS[status].color}>{t(STATUS[status].label)}</Tag>,
    },
    {
      key: 'actions',
      render: (_, request) =>
        request.status !== 'approved' && (
          <Flex gap="small">
            {/* A rejected request can still be approved, in case of a mistake. */}
            <Button
              size="small"
              type="primary"
              disabled={!writable}
              loading={deciding === request.id}
              onClick={() => void decide(request, true)}
            >
              {t('Approve')}
            </Button>
            {request.status === 'pending' && (
              <Popconfirm
                title={t('Reject this request?')}
                description={t('The user cannot ask again.')}
                okText={t('Reject')}
                okButtonProps={{ danger: true }}
                disabled={!writable}
                onConfirm={() => decide(request, false)}
              >
                <Button size="small" danger disabled={!writable || deciding === request.id}>
                  {t('Reject')}
                </Button>
              </Popconfirm>
            )}
            {takesDeposit(gate) && (
              <Button size="small" disabled={!writable} onClick={() => setDeposit({ telegramId: request.telegram_id })}>
                {t('Confirm deposit')}
              </Button>
            )}
          </Flex>
        ),
    },
  ];

  return (
    <div style={{ marginTop: 24 }}>
      <Typography.Title level={5}>{t('Anti-bot protection')}</Typography.Title>
      {gate === 'none' && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          title={t('Every Telegram account gets the free plan at once.')}
        />
      )}
      {settings && <GateSettings settings={settings} writable={writable} onSaved={billing.setData} />}
      <LoadError what={t('free plan requests')} error={requests.error} onRetry={requests.reload} />
      {takesDeposit(gate) && (
        <Button style={{ marginTop: 16 }} disabled={!writable} onClick={() => setDeposit({})}>
          {t('Confirm deposit')}
        </Button>
      )}
      {(takesRequests(gate) || (requests.data?.length ?? 0) > 0) && (
        <Table<FreePlanRequest>
          rowKey="id"
          size="small"
          style={{ marginTop: 16 }}
          title={() => t('Free plan requests')}
          columns={columns}
          dataSource={requests.data ?? []}
          loading={requests.loading && !requests.data}
          pagination={{ pageSize: 10, hideOnSinglePage: true }}
          scroll={{ x: 'max-content' }}
        />
      )}
      {deposit && settings && (
        <DepositModal
          settings={settings}
          telegramId={deposit.telegramId}
          onClose={() => setDeposit(null)}
          onConfirmed={() => {
            setDeposit(null);
            requests.reload();
            onChanged?.();
          }}
        />
      )}
    </div>
  );
}
