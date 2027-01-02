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
import type { HTMLAttributes, PointerEvent as ReactPointerEvent } from 'react';
import { useRef, useState } from 'react';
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
const USERS_COL_ORDER_KEY = 'orbita.users.colOrder';
const USERS_COL_WIDTHS_KEY = 'orbita.users.colWidths';
const DEFAULT_COL_ORDER = [
  'username',
  'status',
  'squads',
  'flags',
  'expire_at',
  'traffic',
  'subscription',
  'extend',
  'actions',
] as const;
const DEFAULT_COL_WIDTHS: Record<string, number> = {
  username: 150,
  status: 140,
  squads: 230,
  flags: 150,
  expire_at: 165,
  traffic: 190,
  subscription: 115,
  extend: 255,
  actions: 215,
};

function loadColOrder(): string[] {
  try {
    const raw = localStorage.getItem(USERS_COL_ORDER_KEY);
    if (raw) {
      const parsed = JSON.parse(raw) as unknown;
      if (Array.isArray(parsed)) {
        const valid = parsed.filter((k): k is string => typeof k === 'string' && (DEFAULT_COL_ORDER as readonly string[]).includes(k));
        const missing = DEFAULT_COL_ORDER.filter((k) => !valid.includes(k));
        if (valid.length > 0) return [...valid, ...missing];
      }
    }
  } catch {
    // Ignore storage read errors.
  }
  return [...DEFAULT_COL_ORDER];
}

function loadColWidths(): Record<string, number> {
  try {
    const raw = localStorage.getItem(USERS_COL_WIDTHS_KEY);
    if (raw) {
      const parsed = JSON.parse(raw) as unknown;
      if (parsed && typeof parsed === 'object') {
        const out: Record<string, number> = {};
        for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
          if (typeof v === 'number' && v >= 70 && v <= 700) out[k] = v;
        }
        return out;
      }
    }
  } catch {
    // Ignore storage read errors.
  }
  return {};
}

interface ResizableDraggableHeaderProps extends HTMLAttributes<HTMLTableCellElement> {
  colKey?: string;
  colWidth?: number;
  isDragging?: boolean;
  dragOffsetX?: number;
  anyDragging?: boolean;
  onStartRailDrag?: (colKey: string, event: ReactPointerEvent<HTMLTableCellElement>) => void;
  onResizeWidth?: (key: string, nextWidth: number) => void;
}

function ResizableDraggableHeaderCell({
  colKey,
  colWidth,
  isDragging,
  dragOffsetX,
  anyDragging,
  onStartRailDrag,
  onResizeWidth,
  style,
  children,
  ...rest
}: ResizableDraggableHeaderProps) {
  if (!colKey) {
    return (
      <th {...rest} style={style}>
        {children}
      </th>
    );
  }
  return (
    <th
      {...rest}
      data-col-key={colKey}
      onPointerDown={(event) => {
        rest.onPointerDown?.(event);
        onStartRailDrag?.(colKey, event);
      }}
      style={{
        ...style,
        position: 'relative',
        cursor: isDragging ? 'grabbing' : 'grab',
        userSelect: 'none',
        whiteSpace: 'nowrap',
        touchAction: 'none',
        zIndex: isDragging ? 20 : style?.zIndex,
        transform: isDragging ? `translate3d(${dragOffsetX ?? 0}px, 0, 0)` : undefined,
        transition: isDragging ? 'none' : anyDragging ? 'transform 160ms cubic-bezier(0.2, 0, 0, 1)' : undefined,
        background: isDragging ? 'rgba(22, 119, 255, 0.22)' : style?.background,
        boxShadow: isDragging
          ? '0 6px 18px rgba(0, 0, 0, 0.45), inset 0 -2px 0 #1677ff'
          : undefined,
      }}
    >
      {children}
      <span
        role="separator"
        aria-orientation="vertical"
        onClick={(event) => event.stopPropagation()}
        onPointerDown={(event) => {
          event.preventDefault();
          event.stopPropagation();
          const startX = event.clientX;
          const th = event.currentTarget.parentElement;
          const startWidth = colWidth ?? th?.getBoundingClientRect().width ?? 140;
          const handleMove = (moveEvent: PointerEvent) => {
            const nextWidth = Math.max(70, Math.min(700, Math.round(startWidth + (moveEvent.clientX - startX))));
            onResizeWidth?.(colKey, nextWidth);
          };
          const handleUp = () => {
            window.removeEventListener('pointermove', handleMove);
            window.removeEventListener('pointerup', handleUp);
            window.removeEventListener('pointercancel', handleUp);
          };
          window.addEventListener('pointermove', handleMove);
          window.addEventListener('pointerup', handleUp);
          window.addEventListener('pointercancel', handleUp);
        }}
        style={{
          position: 'absolute',
          top: 0,
          right: 0,
          bottom: 0,
          width: 10,
          cursor: 'col-resize',
          zIndex: 25,
        }}
      />
    </th>
  );
}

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
  const [colOrder, setColOrder] = useState<string[]>(loadColOrder);
  const colOrderRef = useRef<string[]>(colOrder);
  colOrderRef.current = colOrder;
  const [colWidths, setColWidths] = useState<Record<string, number>>(loadColWidths);
  const [dragState, setDragState] = useState<{ key: string; offsetX: number } | null>(null);
  const [qrUser, setQRUser] = useState<User | null>(null);

  const startRailDrag = (colKey: string, event: ReactPointerEvent<HTMLTableCellElement>) => {
    if (event.button !== 0) return;
    const th = event.currentTarget;
    const tr = th.parentElement;
    if (!tr) return;

    let originX = event.clientX;
    let active = false;

    const getWidthOf = (key: string) => {
      const cell = tr.querySelector<HTMLTableCellElement>(`th[data-col-key="${key}"]`);
      return cell?.getBoundingClientRect().width ?? DEFAULT_COL_WIDTHS[key] ?? 140;
    };

    const handleMove = (moveEvent: PointerEvent) => {
      let dx = moveEvent.clientX - originX;
      if (!active) {
        if (Math.abs(dx) < 5) return;
        active = true;
        document.body.style.userSelect = 'none';
        document.body.style.cursor = 'grabbing';
      }

      const order = colOrderRef.current;
      let idx = order.indexOf(colKey);
      if (idx < 0) return;

      let nextOrder = order;
      let swapped = false;

      // Live-swap with right neighbor as dragged header crosses its midpoint on the rail.
      while (idx < nextOrder.length - 1) {
        const rightW = getWidthOf(nextOrder[idx + 1]);
        if (dx > rightW * 0.45) {
          if (!swapped) nextOrder = [...nextOrder];
          [nextOrder[idx], nextOrder[idx + 1]] = [nextOrder[idx + 1], nextOrder[idx]];
          idx += 1;
          originX += rightW;
          dx -= rightW;
          swapped = true;
        } else {
          break;
        }
      }

      // Live-swap with left neighbor as dragged header crosses its midpoint on the rail.
      while (idx > 0) {
        const leftW = getWidthOf(nextOrder[idx - 1]);
        if (-dx > leftW * 0.45) {
          if (!swapped) nextOrder = [...nextOrder];
          [nextOrder[idx], nextOrder[idx - 1]] = [nextOrder[idx - 1], nextOrder[idx]];
          idx -= 1;
          originX -= leftW;
          dx += leftW;
          swapped = true;
        } else {
          break;
        }
      }

      if (swapped) {
        colOrderRef.current = nextOrder;
        setColOrder(nextOrder);
      }

      // Gently clamp travel at the outer edges of the header rail.
      const minDx = idx === 0 ? -16 : -260;
      const maxDx = idx === nextOrder.length - 1 ? 16 : 260;
      setDragState({ key: colKey, offsetX: Math.max(minDx, Math.min(maxDx, Math.round(dx))) });
    };

    const handleUp = () => {
      window.removeEventListener('pointermove', handleMove);
      window.removeEventListener('pointerup', handleUp);
      window.removeEventListener('pointercancel', handleUp);
      if (active) {
        document.body.style.userSelect = '';
        document.body.style.cursor = '';
        setDragState(null);
        try {
          localStorage.setItem(USERS_COL_ORDER_KEY, JSON.stringify(colOrderRef.current));
        } catch {
          // Ignore storage write errors.
        }
        // Prevent the trailing click from accidentally toggling column sorting.
        const swallowClick = (clickEvent: MouseEvent) => {
          clickEvent.stopPropagation();
          clickEvent.preventDefault();
        };
        window.addEventListener('click', swallowClick, { capture: true, once: true });
        window.setTimeout(() => window.removeEventListener('click', swallowClick, { capture: true }), 0);
      }
    };

    window.addEventListener('pointermove', handleMove);
    window.addEventListener('pointerup', handleUp);
    window.addEventListener('pointercancel', handleUp);
  };

  const resizeColumn = (key: string, width: number) => {
    setColWidths((prev) => {
      const next = { ...prev, [key]: width };
      try {
        localStorage.setItem(USERS_COL_WIDTHS_KEY, JSON.stringify(next));
      } catch {
        // Ignore storage write errors.
      }
      return next;
    });
  };

  const resetColumns = () => {
    setColOrder([...DEFAULT_COL_ORDER]);
    setColWidths({});
    try {
      localStorage.removeItem(USERS_COL_ORDER_KEY);
      localStorage.removeItem(USERS_COL_WIDTHS_KEY);
    } catch {
      // Ignore storage errors.
    }
  };

  const columnsCustomized =
    JSON.stringify(colOrder) !== JSON.stringify(DEFAULT_COL_ORDER) || Object.keys(colWidths).length > 0;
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

  const baseColumns: Record<string, NonNullable<TableProps<User>['columns']>[number]> = {
    username: {
      key: 'username',
      title: t('Username'),
      dataIndex: 'username',
      sorter: (a, b) => a.username.localeCompare(b.username),
    },
    status: {
      key: 'status',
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
    squads: {
      key: 'squads',
      title: t('Squads'),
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
    flags: {
      key: 'flags',
      title: t('Flags'),
      render: (_, user) => <FlagTags user={user} />,
    },
    expire_at: {
      key: 'expire_at',
      title: t('Expires'),
      render: (_, user) => (user.expire_at ? new Date(user.expire_at).toLocaleString(locale) : t('Never')),
    },
    traffic: {
      key: 'traffic',
      title: t('Traffic'),
      render: (_, user) => <TrafficCell user={user} />,
    },
    subscription: {
      key: 'subscription',
      title: t('Subscription'),
      render: (_, user) => <SubscriptionLink user={user} link={linkOf(user)} onShowQR={() => setQRUser(user)} />,
    },
    extend: {
      key: 'extend',
      title: t('Extend'),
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
    actions: {
      key: 'actions',
      title: '',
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
  };

  const columns: TableProps<User>['columns'] = colOrder
    .filter((key) => key in baseColumns)
    .map((key) => {
      const width = colWidths[key] ?? DEFAULT_COL_WIDTHS[key];
      return {
        ...baseColumns[key],
        width,
        onHeaderCell: () =>
          ({
            colKey: key,
            colWidth: width,
            isDragging: dragState?.key === key,
            dragOffsetX: dragState?.key === key ? dragState.offsetX : 0,
            anyDragging: dragState !== null,
            onStartRailDrag: startRailDrag,
            onResizeWidth: resizeColumn,
          }) as HTMLAttributes<HTMLTableCellElement>,
      };
    });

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
            {columnsCustomized && (
              <Button onClick={resetColumns}>
                {t('Reset columns')}
              </Button>
            )}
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
          components={{ header: { cell: ResizableDraggableHeaderCell } }}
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
