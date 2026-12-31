// Subscriptions page: everything that shapes a subscription apart from the hosts,
// i.e. the global settings and the routing presets. Squads, which apply the presets, have a page
// of their own.
//
// Data flow: every change raises data_version on the server, which makes the
// subscription cache stale. The page therefore reloads the settings after changing a
// preset, to show the current version.
import { DeleteOutlined, EditOutlined, PlusOutlined } from '@ant-design/icons';
import {
  App,
  Button,
  Card,
  Col,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Row,
  Select,
  Space,
  Switch,
  Table,
  Tag,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createRoutingPreset,
  deleteRoutingPreset,
  errorMessage,
  getSubSettings,
  listRoutingPresets,
  updateRoutingPreset,
  updateSubSettings,
} from '../api/client';
import type { RoutingPreset, RoutingPresetInput, SubSettings } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { MAX_NAME_LENGTH, httpsLinkRule, isDomainSuffix, nameRules } from '../validation';

// Limits enforced by the API.
const MAX_ANNOUNCE_LENGTH = 200;
const MAX_UPDATE_INTERVAL_HOURS = 168;
const MAX_CUSTOM_DOMAINS = 1000;

const NO_PROFILE = 'none';

/** The server defaults for a new preset. */
const NEW_PRESET: Partial<RoutingPresetInput> = {
  block_quic_udp443: true,
  direct_local_default: true,
  regional_profile: NO_PROFILE,
  custom_direct_domains: [],
  bittorrent_direct: true,
};

function OnOff({ value }: { value: boolean }) {
  const { t } = useI18n();
  return <Tag color={value ? 'success' : 'default'}>{value ? t('On') : t('Off')}</Tag>;
}

interface SettingsFormProps {
  settings: SubSettings;
  writable: boolean;
  onSaved: (settings: SubSettings) => void;
}

/**
 * Edits the settings. A later change of the settings prop does not touch the fields,
 * so a reload in the background cannot overwrite unsaved input.
 */
function SettingsForm({ settings, writable, onSaved }: SettingsFormProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<SubSettings>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: SubSettings) => {
    setSaving(true);
    try {
      const saved = await updateSubSettings({
        profile_title: values.profile_title,
        announce_text: values.announce_text ?? '',
        support_url: values.support_url ?? '',
        web_page_url: values.web_page_url ?? '',
        update_interval_hours: values.update_interval_hours,
        shuffle_enabled: values.shuffle_enabled,
      });
      form.setFieldsValue(saved);
      onSaved(saved);
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<SubSettings>
      form={form}
      layout="vertical"
      initialValues={settings}
      // Also locked while saving: the response replaces the fields and would
      // discard anything typed in the meantime.
      disabled={!writable || saving}
      onFinish={(values) => void submit(values)}
    >
      <Row gutter={16}>
        <Col xs={24} lg={12}>
          <Form.Item name="profile_title" label={t('Profile title')} rules={nameRules(t, t('Profile title'))}>
            <Input autoComplete="off" maxLength={MAX_NAME_LENGTH} />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item
            name="update_interval_hours"
            label={t('Update interval (hours)')}
            extra={t('How often clients fetch the subscription again')}
            rules={[{ required: true, message: t('Update interval is required') }]}
          >
            <InputNumber
              min={1}
              max={MAX_UPDATE_INTERVAL_HOURS}
              precision={0}
              style={{ width: '100%' }}
            />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item name="support_url" label={t('Support URL')} rules={[httpsLinkRule(t)]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item name="web_page_url" label={t('Web page URL')} rules={[httpsLinkRule(t)]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name="announce_text"
        label={t('Announcement')}
        rules={[
          { max: MAX_ANNOUNCE_LENGTH, message: t('Use at most {max} characters', { max: MAX_ANNOUNCE_LENGTH }) },
        ]}
      >
        <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} showCount />
      </Form.Item>
      <Form.Item
        name="shuffle_enabled"
        label={t('Shuffle hosts')}
        extra={t('Varies the order of hosts between users to spread the load')}
        valuePropName="checked"
      >
        <Switch />
      </Form.Item>
      <Space>
        <Button type="primary" htmlType="submit" loading={saving}>
          {t('Save')}
        </Button>
        {/* Not resetFields: that would restore the values from when the page opened. */}
        <Button onClick={() => form.setFieldsValue(settings)}>{t('Discard changes')}</Button>
      </Space>
    </Form>
  );
}

interface PresetModalProps {
  /** Preset to edit; undefined to create one. */
  preset?: RoutingPreset;
  onClose: () => void;
  onSaved: () => void;
}

function PresetModal({ preset, onClose, onSaved }: PresetModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<RoutingPresetInput>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: RoutingPresetInput) => {
    const body = { ...values, regional_profile: values.regional_profile || NO_PROFILE };
    setSaving(true);
    try {
      const saved = preset
        ? await updateRoutingPreset(preset.id, body)
        : await createRoutingPreset(body);
      message.success(t('Saved {name}', { name: saved.name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={preset ? t('Edit {name}', { name: preset.name }) : t('Create routing preset')}
      okText={preset ? t('Save') : t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <Form<RoutingPresetInput>
        form={form}
        layout="vertical"
        initialValues={preset ?? NEW_PRESET}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="block_quic_udp443"
          label={t('Block QUIC (UDP 443)')}
          extra={t('Browsers then use TCP, which performs better inside the tunnel')}
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="direct_local_default"
          label={t('Local traffic direct')}
          extra={t('Keeps private networks and local names off the tunnel')}
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="bittorrent_direct"
          label={t('BitTorrent direct')}
          extra={t('Sends BitTorrent outside the tunnel, which exposes the user\'s own IP address to peers')}
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        {/* Free text: the profiles are files of the operator, and the API has no
            operation to list them. */}
        <Form.Item
          name="regional_profile"
          label={t('Regional profile')}
          extra={t('Name of a domain list configured on this panel, or "{none}"', { none: NO_PROFILE })}
          rules={[
            {
              pattern: /^[a-z0-9][a-z0-9_-]{0,31}$/,
              message: t('Use 1-32 characters of a-z, 0-9, "_" and "-"'),
            },
          ]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="custom_direct_domains"
          label={t('Custom direct domains')}
          extra={t('Bypass the tunnel, including all subdomains. Separate several with commas or spaces.')}
          rules={[
            {
              validator: async (_rule: unknown, domains: string[] | undefined) => {
                const invalid = domains?.find((domain) => !isDomainSuffix(domain));
                if (invalid !== undefined) throw new Error(t('"{value}" is not a valid domain', { value: invalid }));
                if (domains && domains.length > MAX_CUSTOM_DOMAINS) {
                  throw new Error(t('Use at most {max} domains', { max: MAX_CUSTOM_DOMAINS }));
                }
              },
            },
          ]}
        >
          <Select
            mode="tags"
            open={false}
            tokenSeparators={[',', ' ', '\n']}
            placeholder="example.com"
          />
        </Form.Item>
      </Form>
    </Modal>
  );
}

export function SubscriptionsPage() {
  const { t } = useI18n();
  const { message } = App.useApp();
  const settings = useApi(getSubSettings);
  const presets = useApi(listRoutingPresets);
  const writable = canWrite(useSession());
  const [editing, setEditing] = useState<{ preset?: RoutingPreset } | null>(null);

  const removePreset = async (preset: RoutingPreset) => {
    try {
      await deleteRoutingPreset(preset.id);
      message.success(t('Deleted {name}', { name: preset.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted the preset already.
    presets.reload();
    settings.reload();
  };

  const presetColumns: TableProps<RoutingPreset>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    { title: t('Regional profile'), dataIndex: 'regional_profile' },
    {
      title: t('Block QUIC (UDP 443)'),
      dataIndex: 'block_quic_udp443',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: t('Local traffic direct'),
      dataIndex: 'direct_local_default',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: t('BitTorrent direct'),
      dataIndex: 'bittorrent_direct',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: t('Custom direct domains'),
      dataIndex: 'custom_direct_domains',
      // A preset may hold a thousand domains, which would stretch the table.
      ellipsis: true,
      width: 280,
      render: (domains: string[] | undefined) => domains?.join(', ') || '—',
    },
    {
      title: '',
      key: 'actions',
      render: (_, preset) => (
        <Space>
          <Button
            size="small"
            icon={<EditOutlined />}
            disabled={!writable}
            onClick={() => setEditing({ preset })}
          >
            {t('Edit')}
          </Button>
          <Popconfirm
            title={t('Delete {name}?', { name: preset.name })}
            description={t('Squads using it return to the default policy.')}
            okText={t('Delete')}
            okButtonProps={{ danger: true }}
            disabled={!writable}
            onConfirm={() => removePreset(preset)}
          >
            <Button
              size="small"
              danger
              icon={<DeleteOutlined />}
              disabled={!writable}
              aria-label={t('Delete {name}', { name: preset.name })}
            />
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('subscription settings')} error={settings.error} onRetry={settings.reload} />
      <LoadError what={t('routing presets')} error={presets.error} onRetry={presets.reload} />

      <Card
        title={t('Subscription settings')}
        extra={settings.data && <Tag>{t('Data version {version}', { version: settings.data.data_version })}</Tag>}
        // Only for the first load: the placeholder replaces the form, and with it any
        // unsaved input.
        loading={settings.loading && !settings.data}
      >
        {settings.data && (
          <SettingsForm
            settings={settings.data}
            writable={writable}
            onSaved={(saved) => settings.setData(saved)}
          />
        )}
      </Card>

      <Card
        id="presets"
        title={t('Routing presets')}
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable}
            onClick={() => setEditing({})}
          >
            {t('Create preset')}
          </Button>
        }
      >
        <Table<RoutingPreset>
          rowKey="id"
          columns={presetColumns}
          dataSource={presets.data ?? []}
          loading={presets.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>

      {editing && (
        <PresetModal
          preset={editing.preset}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            presets.reload();
            settings.reload();
          }}
        />
      )}
    </Flex>
  );
}
