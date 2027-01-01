// Overview of the Telegram bot: how it is set up, what it reminds of and whom it can reach.
//
// Boundary: the bot is configured with environment variables, and the API does not tell whether it
// runs. The card names the variables and the place to look instead of showing a made-up status.
// Broadcasts are written in the chat with the bot, never here.
import { Alert, Button, Card, Col, Descriptions, Flex, Row, Statistic, Table, Typography } from 'antd';
import type { TableProps } from 'antd';
import { getBillingSettings, getProxyConfig, listSquads, listUsers } from '../api/client';
import type { Squad } from '../api/client';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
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

/** Shows setup, reminders and broadcast groups read-only. */
export function TelegramBotCard() {
  const { t } = useI18n();
  const users = useApi(listUsers);
  const squads = useApi(listSquads);
  const billing = useApi(getBillingSettings);
  const proxy = useApi(getProxyConfig, BRIDGE_POLL_MS);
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
