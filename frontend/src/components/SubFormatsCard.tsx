// Card for the subscription formats: switches for those that the server offers, and a summary of which
// app gets which one.
//
// Data flow: the switches belong to the subscription settings. The rules of the summary live in the
// subscription server (internal/subserver/ua.go), which has no API for them, so change the table
// together with it.
import { Alert, App, Button, Card, Flex, Form, Switch, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, getSubSettings, updateSubSettings } from '../api/client';
import type { SubSettings } from '../api/client';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { LoadError } from './LoadError';

interface SubFormat {
  /** Value of the "format" parameter. */
  id: string;
  name: MessageKey;
  apps: string[];
  note: MessageKey;
}

const FORMATS: SubFormat[] = [
  {
    id: 'xray',
    name: 'Xray JSON',
    apps: ['Happ', 'INCY', 'v2rayN', 'v2rayNG', 'v2RayTun'],
    note: 'Full profiles with automatic selection and relay failover',
  },
  {
    id: 'singbox',
    name: 'Sing-box',
    apps: ['Hiddify', 'SFA', 'SFI', 'SFM', 'sing-box'],
    note: 'Without XHTTP connections',
  },
  {
    id: 'clash',
    name: 'Clash / Mihomo',
    apps: ['Clash', 'FlClash', 'mihomo'],
    note: 'Without XHTTP connections',
  },
  {
    id: 'uri',
    name: 'Link list (Base64)',
    apps: ['Shadowrocket', 'Streisand'],
    note: 'Also for all unknown apps',
  },
];

/** The format switches of the subscription settings with their names. */
const SWITCHES = [
  { name: 'enable_uri', label: 'SUB (URI)' },
  { name: 'enable_json', label: 'JSON (Xray/Sing-box)' },
  { name: 'enable_clash', label: 'CLASH (YAML)' },
  { name: 'enable_html', label: 'HTML' },
] as const;

type FormatForm = Pick<SubSettings, (typeof SWITCHES)[number]['name']>;

function toForm({ enable_uri, enable_json, enable_clash, enable_html }: SubSettings): FormatForm {
  return { enable_uri, enable_json, enable_clash, enable_html };
}

function FormatSwitches({ settings }: { settings: SubSettings }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const [form] = Form.useForm<FormatForm>();
  const [saving, setSaving] = useState(false);
  const uri = Form.useWatch('enable_uri', form) ?? settings.enable_uri;
  const json = Form.useWatch('enable_json', form) ?? settings.enable_json;
  const clash = Form.useWatch('enable_clash', form) ?? settings.enable_clash;
  // The API refuses this: the page alone configures no app, so nobody could update a subscription.
  const noneLeft = !uri && !json && !clash;

  const submit = async (formats: FormatForm) => {
    setSaving(true);
    try {
      // A PUT replaces all settings, so the others are read again right before.
      const current = await getSubSettings();
      const saved = await updateSubSettings({
        profile_title: current.profile_title,
        announce_text: current.announce_text ?? '',
        support_url: current.support_url ?? '',
        web_page_url: current.web_page_url ?? '',
        update_interval_hours: current.update_interval_hours,
        shuffle_enabled: current.shuffle_enabled,
        ...formats,
      });
      form.setFieldsValue(toForm(saved));
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<FormatForm>
      form={form}
      layout="vertical"
      disabled={!writable || saving}
      initialValues={toForm(settings)}
      onFinish={(formats) => void submit(formats)}
    >
      <Flex wrap gap="large">
        {SWITCHES.map(({ name, label }) => (
          <Form.Item key={name} name={name} label={label} valuePropName="checked">
            <Switch />
          </Form.Item>
        ))}
      </Flex>
      {noneLeft && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 16 }}
          title={t('At least one of SUB, JSON and CLASH must stay on')}
        />
      )}
      <Button type="primary" htmlType="submit" loading={saving} disabled={!writable || noneLeft}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Switches the formats on and off, and lists which app gets which one. */
export function SubFormatsCard() {
  const { t } = useI18n();
  const settings = useApi(getSubSettings);
  const columns: TableProps<SubFormat>['columns'] = [
    { title: t('Format'), dataIndex: 'name', render: (name: MessageKey) => t(name) },
    {
      title: t('Apps'),
      dataIndex: 'apps',
      render: (apps: string[]) => (
        <Flex wrap gap={4}>
          {apps.map((app) => (
            <Tag key={app}>{app}</Tag>
          ))}
        </Flex>
      ),
    },
    {
      title: t('Parameter'),
      dataIndex: 'id',
      render: (id: string) => <Typography.Text code>{`?format=${id}`}</Typography.Text>,
    },
    { title: t('Note'), dataIndex: 'note', render: (note: MessageKey) => t(note) },
  ];
  return (
    <Flex vertical gap="middle">
      <LoadError what={t('subscription settings')} error={settings.error} onRetry={settings.reload} />
      <Card title={t('Offered formats')} loading={settings.loading && !settings.data}>
        <Typography.Paragraph type="secondary">
          {t('An app whose format is off gets another one that it may understand. A link that names a disabled format stops working.')}
        </Typography.Paragraph>
        {settings.data && <FormatSwitches settings={settings.data} />}
      </Card>
      <Card title={t('Supported formats')}>
        <Typography.Paragraph type="secondary">
          {t('The server recognizes the app by its User-Agent. The parameter in the link overrides that.')}
        </Typography.Paragraph>
        <Table<SubFormat>
          size="small"
          rowKey="id"
          columns={columns}
          dataSource={FORMATS}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
