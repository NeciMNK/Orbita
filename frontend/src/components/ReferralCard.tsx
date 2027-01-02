// Card for the referral program: its switch, the rates and levels, and who has referred how many.
//
// Data flow: only owners may load and change the settings; operators see the statistics alone. The
// API computes levels and rewards, this card only shows them. Amounts are entered in units with two
// decimals and sent as integer cents.
import { MinusCircleOutlined, PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Col, Flex, Form, Input, InputNumber, Row, Statistic, Switch, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, getReferralSettings, getReferralStats, updateReferralSettings } from '../api/client';
import type { ReferralSettings, ReferrerStats } from '../api/client';
import { formatMoney, toCents } from '../format';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { currencyCodeRule, nameRules, upperCase } from '../validation';
import { LoadError } from './LoadError';

// Limits enforced by the API.
const MAX_AMOUNT = 1_000_000_000;
const MAX_REFERRALS = 1_000_000;
const MAX_TIERS = 20;
const MAX_DEPTH = 5;

interface TierForm {
  name: string;
  min_referrals: number;
  bonus: number;
  share: number;
  /** Empty: the base value applies. */
  sub_share?: number | null;
}

interface SettingsForm {
  enabled: boolean;
  bonus: number;
  share: number;
  sub_share: number;
  max_depth: number;
  currency: string;
  credit_to_balance: boolean;
  tiers: TierForm[];
}

function toForm(settings: ReferralSettings): SettingsForm {
  return {
    enabled: settings.enabled,
    bonus: settings.signup_bonus_cents / 100,
    share: settings.revenue_share_pct,
    sub_share: settings.sub_referral_pct,
    max_depth: settings.max_depth,
    currency: settings.currency,
    credit_to_balance: settings.credit_to_balance,
    tiers: settings.tiers.map((tier) => ({
      name: tier.name,
      min_referrals: tier.min_referrals,
      bonus: tier.signup_bonus_cents / 100,
      share: tier.revenue_share_pct,
      sub_share: tier.sub_referral_pct,
    })),
  };
}

function TierList() {
  const { t } = useI18n();
  const form = Form.useFormInstance<SettingsForm>();
  const required = (label: string) => [{ required: true, message: t('Required: {label}', { label }) }];

  // Continues after the last level, so that a new row is valid once it has a name.
  const nextTier = (): Partial<TierForm> => {
    const tiers = (form.getFieldValue('tiers') ?? []) as Partial<TierForm>[];
    const highest = Math.max(0, ...tiers.map((tier) => tier?.min_referrals ?? 0));
    return { min_referrals: Math.min(highest + 1, MAX_REFERRALS), bonus: 0, share: 0 };
  };

  return (
    <Form.List name="tiers">
      {(fields, { add, remove }) => (
        <Flex vertical gap="small">
          {fields.map(({ key, name }) => (
            <Row key={key} gutter={8} align="bottom" wrap>
              <Col xs={24} md={6}>
                <Form.Item name={[name, 'name']} label={t('Level name')} rules={nameRules(t, t('Level name'))} style={{ marginBottom: 8 }}>
                  <Input autoComplete="off" />
                </Form.Item>
              </Col>
              <Col xs={12} md={4}>
                <Form.Item
                  name={[name, 'min_referrals']}
                  label={t('From N referrals')}
                  style={{ marginBottom: 8 }}
                  rules={[
                    ...required(t('From N referrals')),
                    {
                      validator: async (_rule: unknown, value: unknown) => {
                        const tiers = (form.getFieldValue('tiers') ?? []) as Partial<TierForm>[];
                        if (value != null && tiers.filter((tier) => tier?.min_referrals === value).length > 1) {
                          throw new Error(t('Another level starts here'));
                        }
                      },
                    },
                  ]}
                >
                  <InputNumber min={1} max={MAX_REFERRALS} precision={0} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={12} md={4}>
                <Form.Item name={[name, 'bonus']} label={t('Bonus per referral')} rules={required(t('Bonus per referral'))} style={{ marginBottom: 8 }}>
                  <InputNumber min={0} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={12} md={4}>
                <Form.Item name={[name, 'share']} label={t('% of payments')} rules={required(t('% of payments'))} style={{ marginBottom: 8 }}>
                  <InputNumber min={0} max={100} precision={0} suffix="%" style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={12} md={4}>
                <Form.Item name={[name, 'sub_share']} label={t('% of referral earnings (level 2+)')} style={{ marginBottom: 8 }}>
                  <InputNumber min={0} max={100} precision={0} suffix="%" placeholder={t('Base')} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={12} md={2}>
                <Button
                  type="text"
                  icon={<MinusCircleOutlined />}
                  aria-label={t('Remove the level')}
                  style={{ marginBottom: 8 }}
                  onClick={() => remove(name)}
                />
              </Col>
            </Row>
          ))}
          <Button type="dashed" icon={<PlusOutlined />} disabled={fields.length >= MAX_TIERS} onClick={() => add(nextTier())}>
            {t('Add level')}
          </Button>
        </Flex>
      )}
    </Form.List>
  );
}

function SettingsSection({ settings, onSaved }: { settings: ReferralSettings; onSaved: (settings: ReferralSettings) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<SettingsForm>();
  const [saving, setSaving] = useState(false);

  const save = async (values: SettingsForm) => {
    setSaving(true);
    try {
      const saved = await updateReferralSettings({
        enabled: values.enabled,
        signup_bonus_cents: toCents(values.bonus),
        revenue_share_pct: values.share,
        sub_referral_pct: values.sub_share,
        max_depth: values.max_depth,
        currency: values.currency ?? '',
        credit_to_balance: values.credit_to_balance,
        tiers: (values.tiers ?? []).map((tier) => ({
          name: tier.name,
          min_referrals: tier.min_referrals,
          signup_bonus_cents: toCents(tier.bonus),
          revenue_share_pct: tier.share,
          sub_referral_pct: tier.sub_share ?? undefined, // a cleared input is null
        })),
      });
      form.setFieldsValue(toForm(saved)); // the API sorts the levels
      onSaved(saved);
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<SettingsForm>
      form={form}
      name="referrals"
      layout="vertical"
      disabled={saving}
      initialValues={toForm(settings)}
      onFinish={(values) => void save(values)}
    >
      <Row gutter={16}>
        <Col xs={24} md={12}>
          <Form.Item
            name="enabled"
            label={t('Reward users for invited friends')}
            valuePropName="checked"
            extra={t('While this is off, the bot mentions no rewards, but invitations are still counted.')}
          >
            <Switch />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item
            name="credit_to_balance"
            label={t('Add rewards to the client balance')}
            valuePropName="checked"
            extra={t('The balance is deducted from the next paid purchase. Otherwise rewards are only counted.')}
          >
            <Switch />
          </Form.Item>
        </Col>
        <Col xs={12} md={8}>
          <Form.Item
            name="bonus"
            label={t('Base bonus per referral')}
            rules={[{ required: true, message: t('Amount is required') }]}
          >
            <InputNumber min={0} max={MAX_AMOUNT} precision={2} style={{ width: '100%' }} />
          </Form.Item>
        </Col>
        <Col xs={12} md={8}>
          <Form.Item
            name="share"
            label={t('Base % of payments')}
            extra={t('Of the net amount of each payment')}
            rules={[{ required: true, message: t('Required: {label}', { label: t('Base % of payments') }) }]}
          >
            <InputNumber min={0} max={100} precision={0} suffix="%" style={{ width: '100%' }} />
          </Form.Item>
        </Col>
        <Col xs={24} md={8}>
          <Form.Item
            name="currency"
            label={t('Currency')}
            extra={t('Empty: set by the first reward. It cannot change after that, and payments in other currencies earn nothing.')}
            normalize={upperCase}
            rules={[currencyCodeRule(t)]}
          >
            <Input autoComplete="off" maxLength={3} placeholder="RUB" />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item
            name="max_depth"
            label={t('Chain depth (levels)')}
            extra={t('1: only the direct referrer earns. 2 and more: also the referrers above.')}
            rules={[{ required: true, message: t('Required: {label}', { label: t('Chain depth (levels)') }) }]}
          >
            <InputNumber min={1} max={MAX_DEPTH} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item
            name="sub_share"
            label={t('% of referral earnings (level 2+)')}
            extra={t('Of what each referral earns through their own referrals. Only used with a chain depth of 2 or more.')}
            rules={[{ required: true, message: t('Required: {label}', { label: t('% of referral earnings (level 2+)') }) }]}
          >
            <InputNumber min={0} max={100} precision={0} suffix="%" style={{ width: '100%' }} />
          </Form.Item>
        </Col>
      </Row>
      <Typography.Title level={5}>{t('Levels')}</Typography.Title>
      <Typography.Paragraph type="secondary">
        {t('From its number of referrals on, a level replaces the base values.')}{' '}
        {t('If its % of referral earnings is empty, the base value stays.')}
      </Typography.Paragraph>
      <TierList />
      <Button type="primary" htmlType="submit" loading={saving} style={{ marginTop: 16 }}>
        {t('Save')}
      </Button>
    </Form>
  );
}

function OwnerSettings({ onSaved }: { onSaved: () => void }) {
  const { t } = useI18n();
  const settings = useApi(getReferralSettings);
  return (
    <>
      <LoadError what={t('the referral settings')} error={settings.error} onRetry={settings.reload} />
      {settings.data && (
        <SettingsSection
          settings={settings.data}
          onSaved={(saved) => {
            settings.setData(saved);
            onSaved();
          }}
        />
      )}
    </>
  );
}

function Referrers() {
  const { t } = useI18n();
  const stats = useApi(getReferralStats);
  const currency = stats.data?.currency ?? '';

  const columns: TableProps<ReferrerStats>['columns'] = [
    { title: t('User'), dataIndex: 'username' },
    { title: t('Referrals'), dataIndex: 'referral_count' },
    { title: t('Level'), dataIndex: 'tier_name', render: (name: string) => <Tag color={name ? 'gold' : undefined}>{name || t('Base level')}</Tag> },
    {
      title: t('Rates'),
      key: 'rates',
      render: (_, row) => {
        const rates = `${formatMoney(row.effective_signup_bonus_cents, currency)} + ${row.effective_revenue_share_pct}%`;
        return row.effective_sub_referral_pct > 0 ? `${rates} (${t('level 2+')}: ${row.effective_sub_referral_pct}%)` : rates;
      },
    },
    { title: t('Earned'), dataIndex: 'earned_cents', render: (cents: number) => formatMoney(cents, currency) },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the referral statistics')} error={stats.error} onRetry={stats.reload} />
      {stats.data && (
        <Flex wrap gap="large">
          <Statistic title={t('Invited clients')} value={stats.data.total_referrals} />
          <Statistic title={t('Rewards granted')} value={formatMoney(stats.data.total_awarded_cents, currency)} />
        </Flex>
      )}
      <Table<ReferrerStats>
        rowKey="user_id"
        size="small"
        columns={columns}
        dataSource={stats.data?.referrers ?? []}
        loading={stats.loading && !stats.data}
        pagination={{ pageSize: 10, hideOnSinglePage: true }}
        scroll={{ x: 'max-content' }}
      />
    </Flex>
  );
}

/**
 * The card "Referral Program". Show it only to owners and operators. A new revision loads the
 * statistics again, for example after a payment, without touching unsaved settings.
 */
export function ReferralCard({ revision }: { revision: number }) {
  const { t } = useI18n();
  const owner = isOwner(useSession());
  const [saves, setSaves] = useState(0);
  return (
    <Card id="referrals" title={t('Referral Program')}>
      <Flex vertical gap="large">
        {owner && <OwnerSettings onSaved={() => setSaves((n) => n + 1)} />}
        <Referrers key={`${revision}.${saves}`} />
      </Flex>
    </Card>
  );
}
