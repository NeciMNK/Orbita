// Card for the free plan: what it contains, and whether users fall back to it after their paid term.
//
// Data flow: the free plan is the oldest plan with is_free_plan, as in internal/billing. The API
// cannot change a plan, so saving deletes it and creates it again. The automatic downgrade belongs
// to the billing settings and is saved at once by its switch. The protection against bots is in
// FreePlanGate.tsx.
import { Alert, App, Button, Card, Col, Form, Input, InputNumber, Row, Select, Switch, Typography } from 'antd';
import { useState } from 'react';
import {
  createPlan,
  deletePlan,
  errorMessage,
  getBillingSettings,
  updateBillingSettings,
} from '../api/client';
import type { CreatePlanRequest, Plan, SpeedTier } from '../api/client';
import type { ApiState } from '../hooks/useApi';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { nameRules } from '../validation';
import { FreePlanGate } from './FreePlanGate';
import { LoadError } from './LoadError';

const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

interface FreePlanForm {
  name: string;
  traffic_limit_gib?: number | null;
  speed_tier_id?: string;
}

interface FreePlanFormProps {
  /** Absent if there is no free plan yet. */
  plan?: Plan;
  tiers: SpeedTier[];
  locked: boolean;
  onSaved: () => void;
}

function PlanForm({ plan, tiers, locked, onSaved }: FreePlanFormProps) {
  const { t } = useI18n();
  const { message, modal } = App.useApp();
  const [form] = Form.useForm<FreePlanForm>();
  const [saving, setSaving] = useState(false);

  const save = async (values: FreePlanForm) => {
    const body: CreatePlanRequest = {
      name: values.name,
      price_cents: 0,
      currency: plan?.currency ?? 'RUB',
      duration_days: 0, // the free plan is always perpetual
      traffic_limit_bytes: Math.round((values.traffic_limit_gib ?? 0) * GIB),
      speed_tier_id: values.speed_tier_id ?? '',
      is_free_plan: true,
    };
    setSaving(true);
    try {
      // First, because names are unique.
      if (plan) await deletePlan(plan.id);
      try {
        await createPlan(body);
      } catch (error) {
        // Without a free plan, the bot and the downgrade would stop working.
        if (plan) {
          const { id: _id, ...previous } = plan;
          await createPlan(previous);
        }
        throw error;
      }
      message.success(t('Free plan saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
      onSaved(); // also after a failure, as the plan may have a new ID
    }
  };

  const submit = (values: FreePlanForm) => {
    if (!plan) {
      void save(values);
      return;
    }
    modal.confirm({
      title: t('Replace the free plan?'),
      content: t('The plan is deleted and created again. Current free users keep their limits, but are no longer linked to a plan. The new values apply to users who get the plan from now on.'),
      okText: t('Save'),
      onOk: () => save(values),
    });
  };

  return (
    <Form<FreePlanForm>
      form={form}
      layout="vertical"
      disabled={locked || saving}
      initialValues={{
        name: plan?.name ?? t('Free plan'),
        traffic_limit_gib: (plan?.traffic_limit_bytes ?? 0) / GIB,
        speed_tier_id: plan?.speed_tier_id || undefined,
      }}
      onFinish={submit}
    >
      <Row gutter={16}>
        <Col xs={24} md={8}>
          <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
            <Input autoComplete="off" />
          </Form.Item>
        </Col>
        <Col xs={24} md={8}>
          <Form.Item
            name="traffic_limit_gib"
            label={t('Monthly traffic limit (GiB)')}
            extra={t('0 means unlimited')}
          >
            <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
          </Form.Item>
        </Col>
        <Col xs={24} md={8}>
          <Form.Item name="speed_tier_id" label={t('Speed tier')}>
            <Select allowClear placeholder={t('None')} options={tiers.map(({ id, name }) => ({ value: id, label: name }))} />
          </Form.Item>
        </Col>
      </Row>
      <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
        {t('The free plan is perpetual and limited by monthly traffic, speed tier, or both.')}
      </Typography.Paragraph>
      <Button type="primary" htmlType="submit" loading={saving}>
        {plan ? t('Save') : t('Create free plan')}
      </Button>
    </Form>
  );
}

interface FreePlanCardProps {
  plans: ApiState<Plan[]>;
  tiers: SpeedTier[];
  /** Called after the protection has issued an account or booked a deposit. */
  onChanged?: () => void;
}

/** Edits the free plan, its protection and the automatic downgrade. The page owns the loaded plans. */
export function FreePlanCard({ plans, tiers, onChanged }: FreePlanCardProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const billing = useApi(getBillingSettings);
  const [switching, setSwitching] = useState(false);
  const freePlans = plans.data?.filter((plan) => plan.is_free_plan) ?? [];
  const plan = freePlans.at(0);

  const switchDowngrade = async (on: boolean) => {
    setSwitching(true);
    try {
      // Read again, because the request also replaces the other settings.
      const current = await getBillingSettings();
      billing.setData(await updateBillingSettings({ ...current, auto_downgrade_free: on }));
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSwitching(false);
    }
  };

  return (
    <>
      <LoadError what={t('billing settings')} error={billing.error} onRetry={billing.reload} />
      <Card id="free-plan" title={t('Free plan')} loading={plans.loading && !plans.data}>
        <Typography.Paragraph type="secondary">
          {t('The Telegram bot issues the oldest free plan, once per Telegram account')}
        </Typography.Paragraph>
        {plans.data && !plan && (
          <Alert type="info" showIcon style={{ marginBottom: 16 }} title={t('There is no free plan yet')} />
        )}
        {freePlans.length > 1 && (
          // The plan would be created again as the newest one, and another would take its place.
          <Alert
            type="warning"
            showIcon
            style={{ marginBottom: 16 }}
            title={t('There are several free plans. Only the oldest is used; delete the others to edit it here.')}
          />
        )}
        {plans.data && (
          <PlanForm
            key={plan?.id ?? 'new'} // new initial values for a new plan
            plan={plan}
            tiers={tiers}
            locked={!writable || freePlans.length > 1}
            onSaved={plans.reload}
          />
        )}
        <Form layout="vertical" style={{ marginTop: 24 }}>
          <Form.Item
            label={t('Move users to the free plan after their paid term')}
            extra={t('If this is off, they are locked out until they pay. The grace period still applies.')}
            style={{ marginBottom: 0 }}
          >
            <Switch
              aria-label={t('Move users to the free plan after their paid term')}
              checked={billing.data?.auto_downgrade_free ?? false}
              loading={switching}
              disabled={!writable || !billing.data}
              onChange={(on) => void switchDowngrade(on)}
            />
          </Form.Item>
        </Form>
        <FreePlanGate billing={billing} writable={writable} onChanged={onChanged} />
      </Card>
    </>
  );
}
