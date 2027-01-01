// Confirms a payment that a client made outside of the panel, such as a bank transfer.
//
// The API extends the client by what was paid and books what was received, in one step. The
// reference is chosen once per dialog: if an answer gets lost and the admin confirms again, the API
// recognizes the payment instead of booking it twice.
//
// A verification deposit that the client paid for the free plan is added by the API to the first paid
// purchase. The dialog therefore suggests to collect only the rest of the price.
import { Alert, App, Form, Input, InputNumber, Modal, Select, Typography } from 'antd';
import { useState } from 'react';
import { createPayment, errorMessage } from '../api/client';
import type { Plan, User } from '../api/client';
import { formatMoney, toCents } from '../format';
import { useI18n } from '../i18n';
import { newReference } from '../reference';
import { currencyRules, upperCase } from '../validation';

const MIN_AMOUNT = 0.01;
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
  const userId = Form.useWatch('user_id', form);
  const planId = Form.useWatch('plan_id', form);
  const client = users.find((user) => user.id === userId);
  const plan = paidPlans.find((item) => item.id === planId);
  const credit = client?.credit_cents ?? 0;
  const creditCurrency = client?.credit_currency ?? '';

  // The net amount follows the gross one until the admin enters a fee.
  const setGross = (amount: number | null) => {
    if (!form.isFieldTouched('net')) form.setFieldValue('net', amount);
  };

  const applyPlan = (id: string | undefined, payer = client) => {
    const chosen = paidPlans.find((item) => item.id === id);
    if (!chosen) return;
    const deducted = payer?.credit_currency === chosen.currency ? payer.credit_cents : 0;
    // The API books no empty payment, so at least the smallest amount is left to collect.
    const amount = Math.max((chosen.price_cents - deducted) / 100, MIN_AMOUNT);
    form.setFieldsValue({ gross: amount, currency: chosen.currency });
    setGross(amount);
  };

  const applyUser = (id: string) => {
    const payer = users.find((user) => user.id === id);
    const selected = form.getFieldValue('plan_id') as string | undefined;
    if (selected) {
      // The deposit differs between clients. An amount that the admin has typed stays.
      if (!form.isFieldTouched('gross')) applyPlan(selected, payer);
    } else if (payer?.plan_id && paidPlans.some((item) => item.id === payer.plan_id)) {
      form.setFieldValue('plan_id', payer.plan_id);
      applyPlan(payer.plan_id, payer);
    }
  };

  const submit = async (values: PaymentForm) => {
    setSaving(true);
    try {
      const { entry, user, applied_credit_cents: applied } = await createPayment({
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
      if (applied > 0) {
        message.info(t('Deposit deducted: {amount}', { amount: formatMoney(applied, entry.currency) }));
      }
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
          <Select options={paidPlans.map(({ id, name }) => ({ value: id, label: name }))} onChange={(id: string) => applyPlan(id)} />
        </Form.Item>
        {credit > 0 && (
          <Alert
            type={plan && plan.currency !== creditCurrency ? 'warning' : 'info'}
            showIcon
            style={{ marginBottom: 16 }}
            title={t('The client has a verification deposit of {amount}', { amount: formatMoney(credit, creditCurrency) })}
            description={
              plan && plan.currency !== creditCurrency
                ? t('The plan has another currency, so the deposit is not deducted from this payment.')
                : t('It is automatically deducted from this first paid purchase. Collect only the rest of the price.')
            }
          />
        )}
        <Form.Item
          name="gross"
          label={t('Paid by client')}
          extra={t('Decides how long the subscription is extended')}
          rules={[{ required: true, message: t('Amount is required') }]}
        >
          <InputNumber min={MIN_AMOUNT} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} onChange={setGross} />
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
          <InputNumber min={MIN_AMOUNT} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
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
