// Users page: the VPN users with their traffic, expiry, squads and subscription link. Details and
// editing are in dialogs of their own (UserInfoModal, UserEditModal).
//
// Data flow: the link consists of the public URL of the subscription server and the token of the
// user. Only the panel knows that URL, as subscriptions have a port or domain of their own. A link
// is a credential: it is shown on request, not in the table.
import { EditOutlined, InfoCircleOutlined, PlusOutlined, QrcodeOutlined, ReloadOutlined, TeamOutlined } from '@ant-design/icons';
import {
  App,
  Button,
  Card,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Progress,
  QRCode,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createUser,
  deleteUser,
  errorMessage,
  extendUser,
  getSubSettings,
  listHosts,
  listNodes,
  listSquads,
  listUsers,
  updateUser,
  updateUserSquads,
} from '../api/client';
import type { Squad, User, UserStatus } from '../api/client';
import { DeleteButton } from '../components/DeleteButton';
import { LoadError } from '../components/LoadError';
import { UserEditModal } from '../components/UserEditModal';
import { UserInfoModal } from '../components/UserInfoModal';
import { USER_STATUS_COLORS } from '../components/userStatus';
import { formatBytes } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';
import { noMarkupRule } from '../validation';

const EXTEND_DAYS = [1, 3, 7, 14, 30];
const MAX_DAYS = 3650; // enforced by the API
const MAX_USERNAME_LENGTH = 64; // enforced by the API
const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

function signedDays(days: number, t: Translate): string {
  return t('{days}d', { days: `${days > 0 ? '+' : ''}${days}` });
}

function FlagTags({ user }: { user: User }) {
  const { t } = useI18n();
  // The longer period counts, as on the server, which grants none on a free plan.
  const graceDays = user.is_free_plan ? 0 : Math.max(user.grace_days ?? 0, user.effective_policy.grace_days);
  return (
    <Flex wrap gap={4}>
      {user.is_free_plan && <Tag color="blue">{t('Free')}</Tag>}
      {user.effective_is_trusted && <Tag color="green">{t('Trusted')}</Tag>}
      {user.is_friend && <Tag color="purple">{t('Friend')}</Tag>}
      {user.is_non_paying && <Tag color="orange">{t('Non-Paying')}</Tag>}
      {graceDays > 0 && <Tag color="gold">{t('Grace {days}d', { days: graceDays })}</Tag>}
    </Flex>
  );
}

const HIGH_TRAFFIC_PERCENT = 80;

/** Used and allowed traffic, with a bar for users that have a limit. */
function TrafficCell({ user }: { user: User }) {
  const { t } = useI18n();
  const { traffic_used_bytes: used, traffic_limit_bytes: limit } = user;
  if (limit <= 0) return `${formatBytes(used)} / ${t('unlimited')}`;
  const percent = Math.min(100, Math.round((used / limit) * 100));
  return (
    <div style={{ minWidth: 160 }}>
      {formatBytes(used)} / {formatBytes(limit)}
      <Progress
        aria-label={`${t('Traffic')}: ${user.username}`}
        percent={percent}
        size="small"
        status={used >= limit ? 'exception' : 'normal'}
        strokeColor={used < limit && percent >= HIGH_TRAFFIC_PERCENT ? '#faad14' : undefined}
      />
    </div>
  );
}

interface SubscriptionLinkProps {
  user: User;
  /** Empty if the panel does not know the public URL. */
  link: string;
  onShowQR: () => void;
}

/** Buttons that show the subscription link as a QR code and copy it. */
function SubscriptionLink({ user, link, onShowQR }: SubscriptionLinkProps) {
  const { t } = useI18n();
  const qrLabel = t('QR code of {name}', { name: user.username });
  return (
    <Space>
      <Tooltip title={link ? qrLabel : t('Set ORBITA_SUB_PUBLIC_URL or the subscription domain of the Edge Proxy first')}>
        <Button size="small" icon={<QrcodeOutlined />} aria-label={qrLabel} disabled={!link} onClick={onShowQR} />
      </Tooltip>
      {link && (
        <Typography.Text copyable={{ text: link, tooltips: [t('Copy subscription link'), t('Copied')] }} />
      )}
    </Space>
  );
}

function QRCodeModal({ user, link, onClose }: { user: User; link: string; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <Modal open title={t('Subscription of {name}', { name: user.username })} footer={null} onCancel={onClose}>
      <Flex vertical align="center" gap="middle">
        {/* Dark on white whatever the theme is: many scanners cannot read inverted codes. */}
        <QRCode value={link} size={260} color="#000" bgColor="#fff" />
        <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
          {link}
        </Typography.Text>
        <Typography.Text type="secondary">
          {t('The link is personal. Anyone who has it can use the subscription.')}
        </Typography.Text>
      </Flex>
    </Modal>
  );
}

interface CreateUserForm {
  username: string;
  expire_days?: number | null;
  traffic_limit_gib?: number | null;
  is_free_plan?: boolean;
  is_trusted?: boolean;
}

interface CreateUserModalProps {
  onClose: () => void;
  onCreated: () => void;
}

function CreateUserModal({ onClose, onCreated }: CreateUserModalProps) {
  const { t } = useI18n();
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
      message.success(t('Created {name}', { name: user.username }));
      if (values.is_trusted) {
        try {
          await updateUser(user.id, { is_trusted: true }); // creating does not accept the flag
        } catch (error) {
          // The user exists, so the dialog must close: a second attempt would be a conflict.
          message.error(errorMessage(error));
        }
      }
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Create user')}
      okText={t('Create')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<CreateUserForm>
        form={form}
        layout="vertical"
        initialValues={{ expire_days: 30, traffic_limit_gib: 0, is_free_plan: false, is_trusted: false }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item
          name="username"
          label={t('Username')}
          rules={[
            { required: true, message: t('Username is required') },
            { max: MAX_USERNAME_LENGTH, message: t('Use at most {max} characters', { max: MAX_USERNAME_LENGTH }) },
            noMarkupRule(t),
            {
              validator: async (_rule: unknown, value: unknown) => {
                if (typeof value === 'string' && value !== value.trim()) {
                  throw new Error(t('Remove the spaces around the username'));
                }
              },
            },
          ]}
        >
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        <Form.Item name="expire_days" label={t('Expires after (days)')} extra={t('0 means never')}>
          <InputNumber min={0} max={MAX_DAYS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="traffic_limit_gib" label={t('Traffic limit (GiB)')} extra={t('0 means unlimited')}>
          <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="is_free_plan" label={t('Free plan')} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="is_trusted" label={t('Trusted user')} valuePropName="checked">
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
  const { t } = useI18n();
  const [days, setDays] = useState<number | null>(null);
  return (
    <Modal
      open
      title={t('Adjust {name}', { name: user.username })}
      okText={days ? t('Apply {days}', { days: signedDays(days, t) }) : t('Apply')}
      okButtonProps={{ disabled: !days }}
      confirmLoading={saving}
      onOk={() => {
        if (days) onSubmit(days);
      }}
      onCancel={onClose}
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">
          {t('Number of days to add. A negative number shortens the subscription.')}
        </Typography.Text>
        <InputNumber<number>
          autoFocus
          aria-label={t('Days')}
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

/** Squads of a user and what they result in together. */
function SquadTags({ user, squads }: { user: User; squads: Squad[] }) {
  const { t } = useI18n();
  const policy = user.effective_policy;
  return (
    <Flex wrap gap={4} style={{ maxWidth: 320 }}>
      {/* Falls back to the ID, so that the squads stay visible if their names failed to load. */}
      {user.squad_ids.map((id) => (
        <Tag key={id}>{squads.find((squad) => squad.id === id)?.name ?? id}</Tag>
      ))}
      {policy.billing_exempt && <Tag color="green">{t('No payment')}</Tag>}
      {policy.unlimited_while_member && <Tag color="cyan">{t('No expiry')}</Tag>}
      {/* Exempt users always have 100%, which would only repeat the first badge. */}
      {!policy.billing_exempt && policy.discount_pct > 0 && (
        <Tag color="gold">{t('Discount {percent}%', { percent: policy.discount_pct })}</Tag>
      )}
    </Flex>
  );
}

interface UserSquadsModalProps {
  user: User;
  squads: Squad[];
  onClose: () => void;
  onSaved: (user: User) => void;
}

function UserSquadsModal({ user, squads, onClose, onSaved }: UserSquadsModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [ids, setIds] = useState(user.squad_ids);
  const [saving, setSaving] = useState(false);

  const save = async () => {
    setSaving(true);
    try {
      const updated = await updateUserSquads(user.id, ids);
      message.success(t('Saved {name}', { name: updated.username }));
      onSaved(updated);
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Squads of {name}', { name: user.username })}
      okText={t('Save')}
      confirmLoading={saving}
      onOk={() => void save()}
      onCancel={onClose}
    >
      <Flex vertical gap="small">
        <Typography.Text type="secondary">
          {t('A user can be in several squads. One squad that does not pay is enough to pay nothing.')}
        </Typography.Text>
        <Select
          mode="multiple"
          allowClear
          aria-label={t('Squads')}
          value={ids}
          onChange={setIds}
          disabled={saving}
          showSearch={{ optionFilterProp: 'label' }}
          options={squads.map(({ id, name }) => ({ value: id, label: name }))}
          style={{ width: '100%' }}
        />
      </Flex>
    </Modal>
  );
}

const USERS_PAGE_SIZE_KEY = 'orbita.users.pageSize';
const USERS_PAGE_SIZE_OPTIONS = [10, 20, 50, 100, 200, 0] as const; // 0 means show all without pagination

function loadUsersPageSize(): number {
  try {
    const raw = localStorage.getItem(USERS_PAGE_SIZE_KEY);
    if (raw !== null) {
      const parsed = Number(raw);
      if ((USERS_PAGE_SIZE_OPTIONS as readonly number[]).includes(parsed)) return parsed;
    }
  } catch {
    // Storage may be blocked; fall back to default.
  }
  return 20;
}

export function UsersPage() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const users = useApi(listUsers);
  const subSettings = useApi(getSubSettings);
  const squads = useApi(listSquads);
  const hosts = useApi(listHosts);
  const nodes = useApi(listNodes);
  const session = useSession();
  const writable = canWrite(session);
  const [creating, setCreating] = useState(false);
  const [pageSize, setPageSize] = useState<number>(loadUsersPageSize);
  const [qrUser, setQRUser] = useState<User | null>(null);
  const [squadsUser, setSquadsUser] = useState<User | null>(null);
  // IDs, so that the dialogs follow changes of the user.
  const [infoId, setInfoId] = useState<string | null>(null);
  const [editId, setEditId] = useState<string | null>(null);
  const [togglingId, setTogglingId] = useState<string | null>(null);
  const [customUser, setCustomUser] = useState<User | null>(null);
  const [extendingId, setExtendingId] = useState<string | null>(null);

  const { public_url: publicURL = '', sub_base_path: subPath = '' } = subSettings.data ?? {};
  const linkOf = (user: User) => (publicURL ? `${publicURL}${subPath}/${user.sub_token}` : '');

  const replaceUser = (updated: User) =>
    users.setData((current) => current?.map((item) => (item.id === updated.id ? updated : item)));

  const extend = async (user: User, days: number) => {
    setExtendingId(user.id);
    try {
      const updated = await extendUser(user.id, { days });
      replaceUser(updated);
      setCustomUser(null);
      message.success(`${updated.username}: ${signedDays(days, t)}`);
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setExtendingId(null);
    }
  };

  const infoUser = users.data?.find((user) => user.id === infoId);
  const editUser = users.data?.find((user) => user.id === editId);

  const toggle = async (user: User, on: boolean) => {
    setTogglingId(user.id);
    try {
      replaceUser(await updateUser(user.id, { status: on ? 'active' : 'disabled' }));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setTogglingId(null);
    }
  };

  const removeUser = async (user: User) => {
    try {
      await deleteUser(user.id);
      message.success(t('Deleted {name}', { name: user.username }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, as another admin may have deleted the user already.
    users.reload();
  };

  const columns: TableProps<User>['columns'] = [
    {
      title: t('Username'),
      dataIndex: 'username',
      sorter: (a, b) => a.username.localeCompare(b.username),
    },
    {
      title: t('Status'),
      dataIndex: 'status',
      render: (status: UserStatus, user) => (
        <Space>
          <Switch
            size="small"
            aria-label={t('Access of {name}', { name: user.username })}
            checked={status !== 'disabled'}
            loading={togglingId === user.id}
            disabled={!writable || togglingId !== null || users.loading}
            onChange={(on) => void toggle(user, on)}
          />
          <Tag color={USER_STATUS_COLORS[status]}>{t(status)}</Tag>
        </Space>
      ),
    },
    {
      title: t('Flags'),
      key: 'flags',
      render: (_, user) => <FlagTags user={user} />,
    },
    {
      title: t('Squads'),
      key: 'squads',
      render: (_, user) => (
        <Flex align="center" gap="small">
          <SquadTags user={user} squads={squads.data ?? []} />
          <Button
            size="small"
            icon={<TeamOutlined />}
            disabled={!writable || !squads.data || users.loading}
            onClick={() => setSquadsUser(user)}
          >
            {t('Squads')}
          </Button>
        </Flex>
      ),
    },
    {
      title: t('Expires'),
      key: 'expire_at',
      render: (_, user) => (user.expire_at ? new Date(user.expire_at).toLocaleString(locale) : t('Never')),
    },
    {
      title: t('Traffic'),
      key: 'traffic',
      render: (_, user) => <TrafficCell user={user} />,
    },
    {
      title: t('Subscription'),
      key: 'subscription',
      render: (_, user) => <SubscriptionLink user={user} link={linkOf(user)} onShowQR={() => setQRUser(user)} />,
    },
    {
      title: t('Extend'),
      key: 'extend',
      render: (_, user) => {
        // Extending has no effect on unlimited users, except to reactivate them. The free plan has no
        // expiry either, but there the days start a paid term.
        const unlimited = !user.expire_at && !user.is_free_plan && user.status !== 'expired';
        const hint = user.is_free_plan ? t('Grant paid subscription (+days)') : undefined;
        const disabled = !writable || unlimited || extendingId !== null || users.loading;
        return (
          <Tooltip title={unlimited ? t('This user never expires') : hint}>
            <span>
              <Space.Compact size="small">
                {EXTEND_DAYS.map((days) => (
                  <Button key={days} disabled={disabled} onClick={() => void extend(user, days)}>
                    {signedDays(days, t)}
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
    {
      title: '',
      key: 'actions',
      render: (_, user) => (
        <Space>
          <Button size="small" icon={<InfoCircleOutlined />} onClick={() => setInfoId(user.id)}>
            {t('Info')}
          </Button>
          <Button size="small" icon={<EditOutlined />} disabled={!writable || users.loading} onClick={() => setEditId(user.id)}>
            {t('Edit')}
          </Button>
          {isOwner(session) && (
            <DeleteButton
              name={user.username}
              description={t('The access ends at once. Ledger entries stay. This cannot be undone.')}
              disabled={users.loading}
              onConfirm={() => removeUser(user)}
            />
          )}
        </Space>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <LoadError what={t('hosts')} error={hosts.error} onRetry={hosts.reload} />
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('subscription settings')} error={subSettings.error} onRetry={subSettings.reload} />
      <Card
        title={t('Users')}
        extra={
          <Space wrap>
            <Select<number>
              value={pageSize}
              style={{ minWidth: 160 }}
              aria-label={t('Per page')}
              options={USERS_PAGE_SIZE_OPTIONS.map((size) => ({
                value: size,
                label: size === 0 ? t('All (unlimited)') : `${size} / ${t('page')}`,
              }))}
              onChange={(size) => {
                setPageSize(size);
                try {
                  localStorage.setItem(USERS_PAGE_SIZE_KEY, String(size));
                } catch {
                  // Ignore storage write errors.
                }
              }}
            />
            <Button icon={<ReloadOutlined />} loading={users.loading} onClick={users.reload}>
              {t('Reload')}
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              disabled={!writable}
              onClick={() => setCreating(true)}
            >
              {t('Create user')}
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
          pagination={
            pageSize === 0
              ? false
              : {
                  pageSize,
                  showSizeChanger: false,
                  showTotal: (total, [from, to]) => `${from}–${to} / ${total}`,
                }
          }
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
      {infoUser && (
        <UserInfoModal
          user={infoUser}
          link={linkOf(infoUser)}
          settings={subSettings.data}
          squads={squads.data}
          hosts={hosts.data}
          nodes={nodes.data}
          onClose={() => setInfoId(null)}
        />
      )}
      {editUser && (
        <UserEditModal
          user={editUser}
          squads={squads.data}
          hosts={hosts.data}
          onClose={() => setEditId(null)}
          onChanged={replaceUser}
        />
      )}
      {qrUser && <QRCodeModal user={qrUser} link={linkOf(qrUser)} onClose={() => setQRUser(null)} />}
      {squadsUser && (
        <UserSquadsModal
          user={squadsUser}
          squads={squads.data ?? []}
          onClose={() => setSquadsUser(null)}
          onSaved={(updated) => {
            replaceUser(updated);
            setSquadsUser(null);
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
