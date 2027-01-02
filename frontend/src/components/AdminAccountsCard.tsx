// Card with all admin accounts of the panel, for owners only.
//
// Data flow: accounts come from /admins, and /nodes supplies the names for the node limit.
//
// Boundary: accounts from the environment of the panel are the way back in if all others are lost,
// so the API refuses to change them. Of the own account only the password can be changed here.
import { EditOutlined, PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Form, Input, Modal, Select, Space, Switch, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createAdmin, deleteAdmin, errorMessage, listAdmins, listNodes, updateAdmin } from '../api/client';
import type { Admin, ClusterNode, Role } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { plainNameRules } from '../validation';
import { DeleteButton } from './DeleteButton';
import { LoadError } from './LoadError';

const MIN_PASSWORD_LENGTH = 12; // enforced by the API

const ROLES: Record<Role, { label: MessageKey; color: string; hint: MessageKey }> = {
  owner: { label: 'owner', color: 'gold', hint: 'Full access, including admins and panel settings' },
  operator: { label: 'operator', color: 'blue', hint: 'Manages users, nodes and hosts' },
  node_admin: { label: 'node_admin', color: 'purple', hint: 'Manages only the selected nodes and the hosts on them, and can add own nodes' },
  viewer: { label: 'viewer', color: 'default', hint: 'Can only look' },
};

interface AdminForm {
  username: string;
  password?: string;
  role: Role;
  allowed_node_ids?: string[];
  disabled: boolean;
}

interface AdminModalProps {
  /** The account to edit; absent to create one. */
  admin?: Admin;
  /** Whether it is the account of the current session. */
  own: boolean;
  nodes: ClusterNode[] | undefined;
  onClose: () => void;
  onSaved: () => void;
}

function AdminModal({ admin, own, nodes, onClose, onSaved }: AdminModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<AdminForm>();
  const [saving, setSaving] = useState(false);
  const role = Form.useWatch('role', form) ?? admin?.role ?? 'node_admin';

  const submit = async (values: AdminForm) => {
    // The API refuses a limit for owners, who could create an unlimited account anyway.
    const allowedNodeIds = values.role === 'owner' ? [] : (values.allowed_node_ids ?? []);
    setSaving(true);
    try {
      if (admin) {
        await updateAdmin(admin.id, {
          ...(values.password && { password: values.password }),
          ...(!own && { role: values.role, allowed_node_ids: allowedNodeIds, disabled: values.disabled }),
        });
      } else {
        await createAdmin({
          username: values.username,
          password: values.password ?? '',
          role: values.role,
          allowed_node_ids: allowedNodeIds,
        });
      }
      message.success(t(admin ? 'Saved {name}' : 'Created {name}', { name: values.username }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={admin ? t('Edit {name}', { name: admin.username }) : t('Add admin')}
      okText={admin ? t('Save') : t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <Form<AdminForm>
        form={form}
        layout="vertical"
        initialValues={admin ?? { role: 'node_admin', allowed_node_ids: [], disabled: false }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item name="username" label={t('Username')} rules={plainNameRules(t, t('Username'))}>
          <Input autoFocus={!admin} autoComplete="off" disabled={admin !== undefined} />
        </Form.Item>
        <Form.Item
          name="password"
          label={t('Password')}
          extra={admin && t('Leave empty to keep the current password')}
          rules={[
            { required: !admin, message: t('Password is required') },
            { min: MIN_PASSWORD_LENGTH, message: t('Use at least {min} characters', { min: MIN_PASSWORD_LENGTH }) },
          ]}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Form.Item name="role" label={t('Role')} extra={t(ROLES[role].hint)}>
          <Select
            disabled={own}
            options={(Object.keys(ROLES) as Role[]).map((value) => ({ value, label: t(ROLES[value].label) }))}
          />
        </Form.Item>
        {role !== 'owner' && (
          <Form.Item
            name="allowed_node_ids"
            label={t('Allowed nodes')}
            extra={
              role === 'node_admin'
                ? t('Optional. Leave it empty to let the admin sign in and add their own servers. They see no other nodes.')
                : t('Empty means all nodes. With a selection, the admin sees only these nodes and their hosts.')
            }
          >
            <Select
              mode="multiple"
              allowClear
              disabled={own || !nodes}
              showSearch={{ optionFilterProp: 'label' }}
              options={nodes?.map(({ id, name }) => ({ value: id, label: name }))}
            />
          </Form.Item>
        )}
        {admin && (
          <Form.Item name="disabled" label={t('Block the login')} valuePropName="checked">
            <Switch disabled={own} />
          </Form.Item>
        )}
        {admin && !own && (
          <Typography.Text type="secondary">{t('Saving logs the admin out everywhere.')}</Typography.Text>
        )}
      </Form>
    </Modal>
  );
}

/** Lists, creates, edits and deletes admin accounts. Render it for owners only. */
export function AdminAccountsCard() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const session = useSession();
  const admins = useApi(listAdmins);
  const nodes = useApi(listNodes);
  const [editing, setEditing] = useState<Admin | 'new' | null>(null);

  const removeAdmin = async (admin: Admin) => {
    try {
      await deleteAdmin(admin.id);
      message.success(t('Deleted {name}', { name: admin.username }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    admins.reload();
  };

  const columns: TableProps<Admin>['columns'] = [
    { title: t('Username'), dataIndex: 'username' },
    {
      title: t('Role'),
      dataIndex: 'role',
      render: (role: Role) => <Tag color={ROLES[role].color}>{t(ROLES[role].label)}</Tag>,
    },
    {
      title: t('Allowed nodes'),
      dataIndex: 'allowed_node_ids',
      render: (ids: string[], admin) => (
        <Flex wrap gap={4} style={{ maxWidth: 320 }}>
          {ids.length === 0
            ? // An empty list is no limit for other roles, but no access for a node_admin.
              t(admin.role === 'node_admin' ? 'Only own nodes, none yet' : 'All nodes')
            : ids.map((id) => <Tag key={id}>{nodes.data?.find((node) => node.id === id)?.name ?? id}</Tag>)}
        </Flex>
      ),
    },
    {
      title: t('Status'),
      dataIndex: 'disabled',
      render: (disabled: boolean) => (
        <Tag color={disabled ? 'default' : 'success'}>{disabled ? t('disabled') : t('active')}</Tag>
      ),
    },
    { title: '2FA', dataIndex: 'totp_enabled', render: (on: boolean) => (on ? t('On') : t('Off')) },
    { title: t('Created at'), dataIndex: 'created_at', render: (time: string) => new Date(time).toLocaleString(locale) },
    {
      title: '',
      key: 'actions',
      render: (_, admin) =>
        admin.source === 'env' ? (
          <Tooltip title={t('Set by the environment of the panel. It can only be changed on the server.')}>
            <Tag>{t('Server')}</Tag>
          </Tooltip>
        ) : (
          <Space>
            <Button size="small" icon={<EditOutlined />} onClick={() => setEditing(admin)}>
              {t('Edit')}
            </Button>
            <DeleteButton
              name={admin.username}
              description={t('The admin is logged out at once.')}
              disabled={admin.id === session.id}
              onConfirm={() => removeAdmin(admin)}
            />
          </Space>
        ),
    },
  ];

  return (
    <>
      <LoadError what={t('the admin accounts')} error={admins.error} onRetry={admins.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <Card
        title={t('Admin accounts')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} onClick={() => setEditing('new')}>
            {t('Add admin')}
          </Button>
        }
      >
        <Table<Admin>
          rowKey="id"
          columns={columns}
          dataSource={admins.data ?? []}
          loading={admins.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {editing && (
        <AdminModal
          admin={editing === 'new' ? undefined : editing}
          own={editing !== 'new' && editing.id === session.id}
          nodes={nodes.data}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            admins.reload();
          }}
        />
      )}
    </>
  );
}
