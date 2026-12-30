import { PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import {
  App,
  Button,
  Card,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createUser, errorMessage, extendUser, listUsers } from '../api/client';
import type { User, UserStatus } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';

const EXTEND_DAYS = [1, 3, 7, 14, 30];
const MAX_DAYS = 3650; // enforced by the API
const MAX_USERNAME_LENGTH = 64; // enforced by the API
const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

const STATUS_COLORS: Record<UserStatus, string> = {
  active: 'success',
  expired: 'error',
  limited: 'warning',
  disabled: 'default',
};

function formatBytes(bytes: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${Number(value.toFixed(2))} ${units[unit]}`;
}

function signedDays(days: number): string {
  return `${days > 0 ? '+' : ''}${days}d`;
}

function FlagTags({ user }: { user: User }) {
  const graceDays = user.grace_days ?? 0;
  return (
    <Flex wrap gap={4}>
      {user.is_free_plan && <Tag color="blue">Free</Tag>}
      {user.is_trusted && <Tag color="green">Trusted</Tag>}
      {user.is_friend && <Tag color="purple">Friend</Tag>}
      {user.is_non_paying && <Tag color="orange">Non-Paying</Tag>}
      {graceDays > 0 && <Tag color="gold">Grace {graceDays}d</Tag>}
    </Flex>
  );
}

interface CreateUserForm {
  username: string;
  expire_days?: number | null;
  traffic_limit_gib?: number | null;
  is_free_plan?: boolean;
}

interface CreateUserModalProps {
  onClose: () => void;
  onCreated: (user: User) => void;
}

function CreateUserModal({ onClose, onCreated }: CreateUserModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<CreateUserForm>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: CreateUserForm) => {
    setSaving(true);
    try {
      const user = await createUser({
        username: values.username,
        expire_days: values.expire_days ?? 0,
        traffic_limit_bytes: Math.round((values.traffic_limit_gib ?? 0) * GIB),
        is_free_plan: values.is_free_plan ?? false,
      });
      message.success(`Created ${user.username}`);
      onCreated(user);
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Create user"
      okText="Create"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateUserForm>
        form={form}
        layout="vertical"
        initialValues={{ expire_days: 30, traffic_limit_gib: 0, is_free_plan: false }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item
          name="username"
          label="Username"
          rules={[
            { required: true, message: 'Username is required' },
            { max: MAX_USERNAME_LENGTH },
            {
              validator: async (_rule: unknown, value: unknown) => {
                if (typeof value === 'string' && value !== value.trim()) {
                  throw new Error('Remove the spaces around the username');
                }
              },
            },
          ]}
        >
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item name="expire_days" label="Expires after (days)" extra="0 means never">
          <InputNumber min={0} max={MAX_DAYS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="traffic_limit_gib" label="Traffic limit (GiB)" extra="0 means unlimited">
          <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="is_free_plan" label="Free plan" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

interface CustomDaysModalProps {
  user: User;
  saving: boolean;
  onClose: () => void;
  onSubmit: (days: number) => void;
}

function CustomDaysModal({ user, saving, onClose, onSubmit }: CustomDaysModalProps) {
  const [days, setDays] = useState<number | null>(null);
  return (
    <Modal
      open
      title={`Adjust ${user.username}`}
      okText={days ? `Apply ${signedDays(days)}` : 'Apply'}
      okButtonProps={{ disabled: !days }}
      confirmLoading={saving}
      onOk={() => {
        if (days) onSubmit(days);
      }}
      onCancel={onClose}
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">
          Number of days to add. A negative number shortens the subscription.
        </Typography.Text>
        <InputNumber<number>
          autoFocus
          aria-label="Days"
          min={-MAX_DAYS}
          max={MAX_DAYS}
          precision={0}
          value={days}
          onChange={setDays}
          style={{ width: '100%' }}
        />
      </Flex>
    </Modal>
  );
}

export function UsersPage() {
  const { message } = App.useApp();
  const users = useApi(listUsers);
  const writable = canWrite(useSession());
  const [creating, setCreating] = useState(false);
  const [customUser, setCustomUser] = useState<User | null>(null);
  const [extendingId, setExtendingId] = useState<string | null>(null);

  const extend = async (user: User, days: number) => {
    setExtendingId(user.id);
    try {
      const updated = await extendUser(user.id, { days });
      users.setData((current) => current?.map((item) => (item.id === updated.id ? updated : item)));
      setCustomUser(null);
      message.success(`${updated.username}: ${signedDays(days)}`);
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setExtendingId(null);
    }
  };

  const columns: TableProps<User>['columns'] = [
    {
      title: 'Username',
      dataIndex: 'username',
      sorter: (a, b) => a.username.localeCompare(b.username),
    },
    {
      title: 'Status',
      dataIndex: 'status',
      render: (status: UserStatus) => <Tag color={STATUS_COLORS[status]}>{status}</Tag>,
    },
    {
      title: 'Flags',
      key: 'flags',
      render: (_, user) => <FlagTags user={user} />,
    },
    {
      title: 'Expires',
      key: 'expire_at',
      render: (_, user) => (user.expire_at ? new Date(user.expire_at).toLocaleString() : 'Never'),
    },
    {
      title: 'Traffic',
      key: 'traffic',
      render: (_, user) =>
        `${formatBytes(user.traffic_used_bytes)} / ${
          user.traffic_limit_bytes > 0 ? formatBytes(user.traffic_limit_bytes) : 'unlimited'
        }`,
    },
    {
      title: 'Extend',
      key: 'extend',
      render: (_, user) => {
        // Extending has no effect on unlimited users, except to reactivate them.
        const unlimited = !user.expire_at && user.status !== 'expired';
        const disabled = !writable || unlimited || extendingId !== null || users.loading;
        return (
          <Tooltip title={unlimited ? 'This user never expires' : undefined}>
            <span>
              <Space.Compact size="small">
                {EXTEND_DAYS.map((days) => (
                  <Button key={days} disabled={disabled} onClick={() => void extend(user, days)}>
                    {signedDays(days)}
                  </Button>
                ))}
                <Button disabled={disabled} onClick={() => setCustomUser(user)}>
                  ±N
                </Button>
              </Space.Compact>
            </span>
          </Tooltip>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="users" error={users.error} onRetry={users.reload} />
      <Card
        title="Users"
        extra={
          <Space>
            <Button icon={<ReloadOutlined />} loading={users.loading} onClick={users.reload}>
              Reload
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              disabled={!writable}
              onClick={() => setCreating(true)}
            >
              Create user
            </Button>
          </Space>
        }
      >
        <Table<User>
          rowKey="id"
          columns={columns}
          dataSource={users.data ?? []}
          loading={users.loading}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {creating && (
        <CreateUserModal
          onClose={() => setCreating(false)}
          onCreated={() => {
            setCreating(false);
            users.reload();
          }}
        />
      )}
      {customUser && (
        <CustomDaysModal
          user={customUser}
          saving={extendingId !== null}
          onClose={() => setCustomUser(null)}
          onSubmit={(days) => void extend(customUser, days)}
        />
      )}
    </Flex>
  );
}
