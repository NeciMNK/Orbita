// Confirms a payment that a client made outside of the panel, such as a bank transfer.
//
// The API extends the client by what was paid and books what was received, in one step. The
// reference is chosen once per dialog: if an answer gets lost and the admin confirms again, the API
// recognizes the payment instead of booking it twice.
import { App, Form, Input, InputNumber, Modal, Select, Typography } from 'antd';
import { useState } from 'react';
import { createPayment, errorMessage } from '../api/client';
import type { Plan, User } from '../api/client';
import { formatMoney, toCents } from '../format';
import { useI18n } from '../i18n';
import { currencyRules, upperCase } from '../validation';

const MAX_AMOUNT = 1_000_000_000; // limit of the API

interface PaymentForm {
  user_id: string;
  plan_id: string;
  gross: number;
  net: number;
  currency: string;
  note?: string;
}

interface ClientPaymentModalProps {
  plans: Plan[];
  users: User[];
  onClose: () => void;
  onConfirmed: () => void;
}

// getRandomValues and not randomUUID, which browsers offer on HTTPS pages only.
function newReference(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return `manual-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`;
}

export function ClientPaymentModal({ plans, users, onClose, onConfirmed }: ClientPaymentModalProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<PaymentForm>();
  const [saving, setSaving] = useState(false);
  const [reference] = useState(newReference);
  const paidPlans = plans.filter((plan) => !plan.is_free_plan);
  const gross = Form.useWatch('gross', form);
  const net = Form.useWatch('net', form);
  const currency = Form.useWatch('currency', form) ?? '';

  // The net amount follows the gross one until the admin enters a fee.
  const setGross = (amount: number | null) => {
    if (!form.isFieldTouched('net')) form.setFieldValue('net', amount);
  };

  const applyPlan = (id: string | undefined) => {
    const plan = paidPlans.find((item) => item.id === id);
    if (!plan) return;
    form.setFieldsValue({ gross: plan.price_cents / 100, currency: plan.currency });
    setGross(plan.price_cents / 100);
  };

  const applyUser = (id: string) => {
    const planId = users.find((user) => user.id === id)?.plan_id;
    if (planId && !form.getFieldValue('plan_id') && paidPlans.some((plan) => plan.id === planId)) {
      form.setFieldValue('plan_id', planId);
      applyPlan(planId);
    }
  };

  const submit = async (values: PaymentForm) => {
    setSaving(true);
    try {
      const { entry, user } = await createPayment({
        external_ref: reference,
        user_id: values.user_id,
        plan_id: values.plan_id,
        amount_cents: toCents(values.gross),
        net_amount_cents: toCents(values.net),
        currency: values.currency,
        note: values.note,
      });
      message.success(
        user.expire_at
          ? t('Payment booked: {days} days added, active until {date}', {
              days: entry.term_days ?? 0,
              date: new Date(user.expire_at).toLocaleDateString(locale),
            })
          : t('Payment booked'),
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
      title={t('Confirm client payment')}
      okText={t('Confirm payment')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<PaymentForm> form={form} layout="vertical" onFinish={(values) => void submit(values)}>
        <Form.Item name="user_id" label={t('User')} rules={[{ required: true, message: t('Select a user') }]}>
          <Select
            options={users.map(({ id, username }) => ({ value: id, label: username }))}
            showSearch={{ optionFilterProp: 'label' }}
            onChange={applyUser}
          />
        </Form.Item>
        <Form.Item name="plan_id" label={t('Plan')} rules={[{ required: true, message: t('Select a plan') }]}>
          <Select options={paidPlans.map(({ id, name }) => ({ value: id, label: name }))} onChange={applyPlan} />
        </Form.Item>
        <Form.Item
          name="gross"
          label={t('Paid by client')}
          extra={t('Decides how long the subscription is extended')}
          rules={[{ required: true, message: t('Amount is required') }]}
        >
          <InputNumber min={0.01} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} onChange={setGross} />
        </Form.Item>
        <Form.Item
          name="net"
          label={t('Actually received (net)')}
          dependencies={['gross']}
          extra={
            gross != null && net != null && net < gross
              ? t('Fee: {amount}', { amount: formatMoney(toCents(gross) - toCents(net), currency) })
              : t('After the fee of the payment provider')
          }
          rules={[
            { required: true, message: t('Amount is required') },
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
          {t('Extends the subscription and adds the received amount to the income.')}
        </Typography.Text>
      </Form>
    </Modal>
  );
}
