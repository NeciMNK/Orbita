// Overview of the Telegram bot: how it is set up, what it reminds of and whom it can reach.
//
// Boundary: the bot is configured with environment variables, and the API does not tell whether it
// runs. Only its languages are set here. The card names the variables and the place to look instead of showing a made-up status.
// Broadcasts are written in the chat with the bot, never here.
import { Alert, App, Button, Card, Col, Descriptions, Flex, Form, Row, Select, Statistic, Table, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  errorMessage,
  getBillingSettings,
  getProxyConfig,
  getTelegramSettings,
  listSquads,
  listUsers,
  updateTelegramSettings,
} from '../api/client';
import type { BotLanguage, Squad, TelegramSettings } from '../api/client';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { BridgeStatusTag } from './BridgeStatusTag';
import { LoadError } from './LoadError';

const BRIDGE_POLL_MS = 10_000;

const VARIABLES: { name: string; description: MessageKey }[] = [
  { name: 'ORBITA_TG_BOT_TOKEN', description: 'Token from @BotFather. It turns the bot on; set it on one panel only.' },
  { name: 'ORBITA_TG_ADMIN_IDS', description: 'Telegram IDs of the admins, separated by commas' },
  { name: 'ORBITA_TG_PROXY', description: 'Proxy for the bot if Telegram is not reachable directly' },
];

// Named in themselves, as in the bot.
const LANGUAGES: { value: BotLanguage; label: string }[] = [
  { value: 'ru', label: 'Русский (ru)' },
  { value: 'en', label: 'English (en)' },
];

function LanguageForm({ settings, onSaved }: { settings: TelegramSettings; onSaved: (settings: TelegramSettings) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const writable = isOwner(useSession());
  const [form] = Form.useForm<TelegramSettings>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled_languages', form) ?? settings.enabled_languages;

  const submit = async (values: TelegramSettings) => {
    setSaving(true);
    try {
      onSaved(await updateTelegramSettings(values));
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    }
    setSaving(false);
  };

  return (
    <Form<TelegramSettings>
      form={form}
      layout="vertical"
      initialValues={settings}
      disabled={!writable}
      onFinish={(values) => void submit(values)}
    >
      <Row gutter={16}>
        <Col xs={24} md={12}>
          <Form.Item
            name="enabled_languages"
            label={t('Bot languages')}
            rules={[{ required: true, type: 'array', min: 1, message: t('Choose at least one language') }]}
          >
            <Select<BotLanguage[]>
              mode="multiple"
              options={LANGUAGES}
              onChange={(languages) => {
                // The API refuses a default that is not offered.
                const first = languages[0];
                if (first && !languages.includes(form.getFieldValue('default_language') as BotLanguage)) {
                  form.setFieldValue('default_language', first);
                }
              }}
            />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item name="default_language" label={t('Default language')} extra={t('For users who have not chosen one')}>
            <Select<BotLanguage> options={LANGUAGES.filter(({ value }) => enabled.includes(value))} />
          </Form.Item>
        </Col>
      </Row>
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Shows setup, reminders and broadcast groups read-only, and lets owners choose the languages. */
export function TelegramBotCard() {
  const { t } = useI18n();
  const users = useApi(listUsers);
  const squads = useApi(listSquads);
  const billing = useApi(getBillingSettings);
  const proxy = useApi(getProxyConfig, BRIDGE_POLL_MS);
  const telegram = useApi(getTelegramSettings);
  const linked = users.data?.filter((user) => user.telegram_id).length;
  const days = billing.data?.remind_days_before;

  const columns: TableProps<Squad>['columns'] = [
    { title: t('Squad'), dataIndex: 'name' },
    { title: t('Members'), dataIndex: 'member_count' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <LoadError what={t('the reminder settings')} error={billing.error} onRetry={billing.reload} />
      <LoadError what={t('the outbound proxy')} error={proxy.error} onRetry={proxy.reload} />
      <LoadError what={t('the languages of the bot')} error={telegram.error} onRetry={telegram.reload} />
      <Card title={t('Telegram bot')}>
        <Flex vertical gap="middle">
          <Alert
            type="info"
            showIcon
            title={t('The bot is set up on the server')}
            description={t('The API does not report whether it runs. After a start, the panel log contains the line "Telegram bot started".')}
          />
          <Descriptions
            column={1}
            size="small"
            items={VARIABLES.map(({ name, description }) => ({
              key: name,
              label: <Typography.Text code>{name}</Typography.Text>,
              children: t(description),
            }))}
          />
          {proxy.data && (
            <Flex vertical gap="small" align="start">
              <Typography.Text strong>{t('Automatic tunnel of the panel (`panel-tech`)')}</Typography.Text>
              <BridgeStatusTag proxy={proxy.data} />
              <Typography.Text type="secondary">
                {t('If Telegram is blocked on this server, the bot can connect through one of the nodes.')}
              </Typography.Text>
              <Button size="small" onClick={() => navigate('settings/panel')}>
                {t('Configure')}
              </Button>
            </Flex>
          )}
        </Flex>
      </Card>
      <Card title={t('Bot languages')} loading={telegram.loading && !telegram.data}>
        <Typography.Paragraph type="secondary">
          {t('With one language, the bot uses it for everybody. With several, each user picks one at the first /start and can change it with /lang.')}
        </Typography.Paragraph>
        {telegram.data && <LanguageForm settings={telegram.data} onSaved={telegram.setData} />}
      </Card>
      <Card title={t('Payment reminders')}>
        <Row gutter={[16, 16]}>
          <Col xs={24} md={12}>
            <Statistic
              title={t('Before the subscription ends')}
              value={days === undefined ? '—' : days > 0 ? t('{days}d', { days }) : t('Off')}
              loading={billing.loading && !billing.data}
            />
          </Col>
          <Col xs={24} md={12}>
            <Statistic
              title={t('Users with a linked Telegram account')}
              value={users.data ? `${linked} / ${users.data.length}` : '—'}
              loading={users.loading && !users.data}
            />
          </Col>
        </Row>
        <Typography.Paragraph type="secondary" style={{ margin: '12px 0 0' }}>
          {t('Users change the reminder for themselves with /remind. Free and non-paying users get none.')}
        </Typography.Paragraph>
      </Card>
      <Card title={t('Broadcast groups')}>
        <Typography.Paragraph type="secondary">
          {t('An admin sends /broadcast to the bot, selects the groups and then writes the message. Only members with a linked Telegram account receive it.')}
        </Typography.Paragraph>
        <Table<Squad>
          size="small"
          rowKey="id"
          columns={columns}
          dataSource={squads.data ?? []}
          loading={squads.loading && !squads.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
