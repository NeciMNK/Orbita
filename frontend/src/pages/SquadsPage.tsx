// Squads page: groups of users that share a routing preset.
//
// Data flow: squads and presets are loaded separately; a squad refers to its preset by ID. The
// members are chosen once, while creating the squad, because the API cannot change them later.
import { PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Form, Input, Modal, Select, Switch, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createSquad, errorMessage, listRoutingPresets, listSquads, listUsers } from '../api/client';
import type { RoutingPreset, Squad } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { nameRules } from '../validation';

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
  const { t } = useI18n();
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
      message.success(t('Created {name}', { name: squad.name }));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Create squad')}
      okText={t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <Form<SquadForm>
        form={form}
        layout="vertical"
        initialValues={{ is_default_free: false }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item name="routing_preset_id" label={t('Routing preset')}>
          <Select
            allowClear
            placeholder={t('Default policy')}
            options={presets.map(({ id, name }) => ({ value: id, label: name }))}
          />
        </Form.Item>
        <Form.Item
          name="user_ids"
          label={t('Members')}
          extra={t('Choose them now: the members of a squad cannot be changed later')}
        >
          <Select
            mode="multiple"
            allowClear
            loading={users.loading}
            showSearch={{ optionFilterProp: 'label' }}
            options={users.data?.map(({ id, username }) => ({ value: id, label: username }))}
          />
        </Form.Item>
        <Form.Item name="is_default_free" label={t('Default free squad')} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

export function SquadsPage() {
  const { t } = useI18n();
  const presets = useApi(listRoutingPresets);
  const squads = useApi(listSquads);
  const writable = canWrite(useSession());
  const [creatingSquad, setCreatingSquad] = useState(false);

  const squadColumns: TableProps<Squad>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Routing preset'),
      dataIndex: 'routing_preset_id',
      render: (id: string | null) =>
        id ? (presets.data?.find((preset) => preset.id === id)?.name ?? id) : t('Default policy'),
    },
    {
      title: t('Default free squad'),
      dataIndex: 'is_default_free',
      render: (value: boolean) => (value ? <Tag color="blue">{t('Yes')}</Tag> : '—'),
    },
    { title: t('Members'), dataIndex: 'member_count' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <LoadError what={t('routing presets')} error={presets.error} onRetry={presets.reload} />
      <Card
        title={t('Squads')}
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!writable}
            onClick={() => setCreatingSquad(true)}
          >
            {t('Create squad')}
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
      {creatingSquad && (
        <SquadModal
          presets={presets.data ?? []}
          onClose={() => setCreatingSquad(false)}
          onCreated={() => {
            setCreatingSquad(false);
            squads.reload();
          }}
        />
      )}
    </Flex>
  );
}
