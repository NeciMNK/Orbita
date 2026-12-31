// Card with the webhooks for external systems, shown on the ledger page and in the panel settings.
//
// Data flow: the card loads the list itself and reloads it after a change. The signing secret comes
// only with the response that creates a webhook, so it is shown once and never stored here.
import { PlusOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Flex, Form, Input, Modal, Select, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { WEBHOOK_EVENTS, createWebhook, deleteWebhook, errorMessage, listWebhooks } from '../api/client';
import type { CreateWebhookRequest, CreatedWebhook, Webhook, WebhookEvent } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { httpsLinkRule, textRule } from '../validation';
import { DeleteButton } from './DeleteButton';
import { LoadError } from './LoadError';

const MIN_SECRET_LENGTH = 16; // enforced by the API

interface WebhookModalProps {
  onClose: () => void;
  onCreated: (webhook: CreatedWebhook) => void;
}

function WebhookModal({ onClose, onCreated }: WebhookModalProps) {
  const { t } = useI18n();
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
      title={t('Add webhook')}
      okText={t('Add')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateWebhookRequest> form={form} layout="vertical" onFinish={(values) => void submit(values)}>
        <Form.Item
          name="url"
          label="URL"
          extra={t('Public https:// address. Internal addresses are refused.')}
          rules={[{ required: true, message: t('URL is required') }, httpsLinkRule(t)]}
        >
          <Input autoFocus autoComplete="off" placeholder="https://billing.example.com/hooks/orbita" />
        </Form.Item>
        <Form.Item name="events" label={t('Events')} rules={[{ required: true, message: t('Select at least one event') }]}>
          <Select mode="multiple" options={WEBHOOK_EVENTS.map((event) => ({ value: event, label: event }))} />
        </Form.Item>
        <Form.Item
          name="secret"
          label={t('Secret')}
          extra={t('Leave empty to generate one')}
          rules={[textRule((text) => text.length >= MIN_SECRET_LENGTH, t('Use at least {min} characters', { min: MIN_SECRET_LENGTH }))]}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
      </Form>
    </Modal>
  );
}

/** Shows the secret of a new webhook. This is the only time it is available. */
function SecretModal({ webhook, onClose }: { webhook: CreatedWebhook; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <Modal
      open
      title={t('Webhook added')}
      onCancel={onClose}
      // A stray click must not hide the secret before it was copied.
      maskClosable={false}
      footer={
        <Button type="primary" onClick={onClose}>
          {t('Done')}
        </Button>
      }
    >
      <Flex vertical gap="middle">
        <Alert type="warning" showIcon title={t('Copy the secret now. It is not shown again.')} />
        <Typography.Paragraph code copyable style={{ marginBottom: 0 }}>
          {webhook.secret}
        </Typography.Paragraph>
        <span>
          {t('The receiver must compare the header X-Orbita-Signature with "sha256=" and the hexadecimal HMAC-SHA256 of the header X-Orbita-Timestamp, a dot and the request body.')}
        </span>
      </Flex>
    </Modal>
  );
}

/** Mount it only for admins who may write; the API answers others with 403. */
export function WebhooksCard() {
  const { t } = useI18n();
  const { message } = App.useApp();
  const webhooks = useApi(listWebhooks);
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<CreatedWebhook | null>(null);

  const remove = async (webhook: Webhook) => {
    try {
      await deleteWebhook(webhook.id);
      message.success(t('Webhook deleted'));
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted it already.
    webhooks.reload();
  };

  const columns: TableProps<Webhook>['columns'] = [
    { title: 'URL', dataIndex: 'url' },
    {
      title: t('Events'),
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
          name={webhook.url}
          description={t('Queued events are dropped.')}
          disabled={false}
          onConfirm={() => remove(webhook)}
        />
      ),
    },
  ];

  return (
    <>
      <LoadError what={t('webhooks')} error={webhooks.error} onRetry={webhooks.reload} />
      <Card
        id="webhooks"
        title={t('Webhooks')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} onClick={() => setCreating(true)}>
            {t('Add webhook')}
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
