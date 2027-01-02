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
  Flex,
  Form,
  Input,
  Modal,
  Popconfirm,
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
} from '../api/client';
import type { RoutingPreset, RoutingPresetInput } from '../api/client';
import { LoadError } from '../components/LoadError';
import { SubSettingsCard } from '../components/SubSettingsCard';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { isDomainSuffix, plainNameRules } from '../validation';

// Limits enforced by the API.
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
        <Form.Item name="name" label={t('Name')} rules={plainNameRules(t, t('Name'))}>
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
      <LoadError what={t('routing presets')} error={presets.error} onRetry={presets.reload} />

      <SubSettingsCard settings={settings} />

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
