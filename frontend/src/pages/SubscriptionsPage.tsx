// Subscriptions page: everything that shapes a subscription apart from the hosts,
// i.e. the global settings, the routing presets and the squads that apply them.
//
// Data flow: every change raises data_version on the server, which makes the
// subscription cache stale. The page therefore reloads the settings after changing a
// preset or squad, to show the current version.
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
  createSquad,
  deleteRoutingPreset,
  errorMessage,
  getSubSettings,
  listRoutingPresets,
  listSquads,
  listUsers,
  updateRoutingPreset,
  updateSubSettings,
} from '../api/client';
import type { RoutingPreset, RoutingPresetInput, Squad, SubSettings } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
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
  return <Tag color={value ? 'success' : 'default'}>{value ? 'On' : 'Off'}</Tag>;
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
      message.success('Settings saved');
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
          <Form.Item name="profile_title" label="Profile title" rules={nameRules('Profile title')}>
            <Input autoComplete="off" maxLength={MAX_NAME_LENGTH} />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item
            name="update_interval_hours"
            label="Update interval (hours)"
            extra="How often clients fetch the subscription again"
            rules={[{ required: true, message: 'Update interval is required' }]}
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
          <Form.Item name="support_url" label="Support URL" rules={[httpsLinkRule]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item name="web_page_url" label="Web page URL" rules={[httpsLinkRule]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name="announce_text"
        label="Announcement"
        rules={[
          { max: MAX_ANNOUNCE_LENGTH, message: `Use at most ${MAX_ANNOUNCE_LENGTH} characters` },
        ]}
      >
        <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} showCount />
      </Form.Item>
      <Form.Item
        name="shuffle_enabled"
        label="Shuffle hosts"
        extra="Varies the order of hosts between users to spread the load"
        valuePropName="checked"
      >
        <Switch />
      </Form.Item>
      <Space>
        <Button type="primary" htmlType="submit" loading={saving}>
          Save
        </Button>
        {/* Not resetFields: that would restore the values from when the page opened. */}
        <Button onClick={() => form.setFieldsValue(settings)}>Discard changes</Button>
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
      message.success(`Saved ${saved.name}`);
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={preset ? `Edit ${preset.name}` : 'Create routing preset'}
      okText={preset ? 'Save' : 'Create'}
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
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="block_quic_udp443"
          label="Block QUIC (UDP 443)"
          extra="Browsers then use TCP, which performs better inside the tunnel"
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="direct_local_default"
          label="Local traffic direct"
          extra="Keeps private networks and local names off the tunnel"
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        <Form.Item
          name="bittorrent_direct"
          label="BitTorrent direct"
          extra="Sends BitTorrent outside the tunnel, which exposes the user's own IP address to peers"
          valuePropName="checked"
        >
          <Switch />
        </Form.Item>
        {/* Free text: the profiles are files of the operator, and the API has no
            operation to list them. */}
        <Form.Item
          name="regional_profile"
          label="Regional profile"
          extra={`Name of a domain list configured on this panel, or "${NO_PROFILE}"`}
          rules={[
            {
              pattern: /^[a-z0-9][a-z0-9_-]{0,31}$/,
              message: 'Use 1-32 characters of a-z, 0-9, "_" and "-"',
            },
          ]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="custom_direct_domains"
          label="Custom direct domains"
          extra="Bypass the tunnel, including all subdomains. Separate several with commas or spaces."
          rules={[
            {
              validator: async (_rule: unknown, domains: string[] | undefined) => {
                const invalid = domains?.find((domain) => !isDomainSuffix(domain));
                if (invalid !== undefined) throw new Error(`"${invalid}" is not a valid domain`);
                if (domains && domains.length > MAX_CUSTOM_DOMAINS) {
                  throw new Error(`Use at most ${MAX_CUSTOM_DOMAINS} domains`);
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

interface SquadForm {
  name: string;
  routing_preset_id?: string;
  is_default_free: boolean;
  user_ids?: string[];
}

interface SquadModalProps {
  presets: RoutingPreset[];
  onClose: () => void;
  onCreated: () => void;
}

function SquadModal({ presets, onClose, onCreated }: SquadModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<SquadForm>();
  const [saving, setSaving] = useState(false);
  // Loaded here and not by the page, as only this modal needs the user list.
  const users = useApi(listUsers);

  const submit = async (values: SquadForm) => {
    setSaving(true);
    try {
      const squad = await createSquad({
        name: values.name,
        routing_preset_id: values.routing_preset_id ?? null,
        is_default_free: values.is_default_free,
        user_ids: values.user_ids ?? [],
      });
      message.success(`Created ${squad.name}`);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Create squad"
      okText="Create"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <LoadError what="users" error={users.error} onRetry={users.reload} />
      <Form<SquadForm>
        form={form}
        layout="vertical"
        initialValues={{ is_default_free: false }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label="Name" rules={nameRules('Name')}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item name="routing_preset_id" label="Routing preset">
          <Select
            allowClear
            placeholder="Default policy"
            options={presets.map(({ id, name }) => ({ value: id, label: name }))}
          />
        </Form.Item>
        <Form.Item
          name="user_ids"
          label="Members"
          extra="Choose them now: the members of a squad cannot be changed later"
        >
          <Select
            mode="multiple"
            allowClear
            loading={users.loading}
            showSearch={{ optionFilterProp: 'label' }}
            options={users.data?.map(({ id, username }) => ({ value: id, label: username }))}
          />
        </Form.Item>
        <Form.Item name="is_default_free" label="Default free squad" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

export function SubscriptionsPage() {
  const { message } = App.useApp();
  const settings = useApi(getSubSettings);
  const presets = useApi(listRoutingPresets);
  const squads = useApi(listSquads);
  const writable = canWrite(useSession());
  const [editing, setEditing] = useState<{ preset?: RoutingPreset } | null>(null);
  const [creatingSquad, setCreatingSquad] = useState(false);

  const removePreset = async (preset: RoutingPreset) => {
    try {
      await deleteRoutingPreset(preset.id);
      message.success(`Deleted ${preset.name}`);
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted the preset already.
    // The server detaches the preset from its squads, so those change as well.
    presets.reload();
    squads.reload();
    settings.reload();
  };

  const presetColumns: TableProps<RoutingPreset>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    { title: 'Regional profile', dataIndex: 'regional_profile' },
    {
      title: 'Block QUIC (UDP 443)',
      dataIndex: 'block_quic_udp443',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: 'Local traffic direct',
      dataIndex: 'direct_local_default',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: 'BitTorrent direct',
      dataIndex: 'bittorrent_direct',
      render: (value: boolean) => <OnOff value={value} />,
    },
    {
      title: 'Custom direct domains',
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
            Edit
          </Button>
          <Popconfirm
            title={`Delete ${preset.name}?`}
            description="Squads using it return to the default policy."
            okText="Delete"
            okButtonProps={{ danger: true }}
            disabled={!writable}
            onConfirm={() => removePreset(preset)}
          >
            <Button
              size="small"
              danger
              icon={<DeleteOutlined />}
              disabled={!writable}
              aria-label={`Delete ${preset.name}`}
            />
          </Popconfirm>
        </Space>
      ),
    },
  ];

  const squadColumns: TableProps<Squad>['columns'] = [
    { title: 'Name', dataIndex: 'name' },
    {
      title: 'Routing preset',
      dataIndex: 'routing_preset_id',
      render: (id: string | null) =>
        id ? (presets.data?.find((preset) => preset.id === id)?.name ?? id) : 'Default policy',
    },
    {
      title: 'Default free squad',
      dataIndex: 'is_default_free',
      render: (value: boolean) => (value ? <Tag color="blue">Yes</Tag> : '—'),
    },
    { title: 'Members', dataIndex: 'member_count' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="subscription settings" error={settings.error} onRetry={settings.reload} />
      <LoadError what="routing presets" error={presets.error} onRetry={presets.reload} />
      <LoadError what="squads" error={squads.error} onRetry={squads.reload} />

      <Card
        title="Subscription settings"
        extra={settings.data && <Tag>Data version {settings.data.data_version}</Tag>}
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
        title="Routing presets"
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable}
            onClick={() => setEditing({})}
          >
            Create preset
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

      <Card
        title="Squads"
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable}
            onClick={() => setCreatingSquad(true)}
          >
            Create squad
          </Button>
        }
      >
        <Table<Squad>
          rowKey="id"
          columns={squadColumns}
          dataSource={squads.data ?? []}
          loading={squads.loading}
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
      {creatingSquad && (
        <SquadModal
          presets={presets.data ?? []}
          onClose={() => setCreatingSquad(false)}
          onCreated={() => {
            setCreatingSquad(false);
            squads.reload();
            settings.reload();
          }}
        />
      )}
    </Flex>
  );
}
