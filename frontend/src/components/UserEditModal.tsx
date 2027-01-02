// Dialog for everything that an admin can change about a user, in three tabs.
//
// Data flow: the form is saved as a whole, but only the fields that were changed are sent, so that
// an open dialog does not undo what another admin or the traffic counter has done since. New
// credentials and the traffic reset apply at once and do not touch unsaved input.
import { ReloadOutlined } from '@ant-design/icons';
import { Alert, App, Button, Col, Flex, Form, Input, InputNumber, Modal, Popconfirm, Row, Select, Switch, Tabs, Typography } from 'antd';
import type { FormRule } from 'antd';
import { useState } from 'react';
import { errorMessage, updateUser } from '../api/client';
import type { Host, Squad, UpdateUserRequest, User } from '../api/client';
import { formatBytes } from '../format';
import { useI18n } from '../i18n';
import type { Translate } from '../i18n';
import { isHttpsLink, plainNameRules } from '../validation';
import { HostSelect } from './HostSelect';

// Limits enforced by the API.
const MAX_COMMENT_LENGTH = 500;
const MAX_CONNECTIONS = 10_000;
const MAX_GRACE_DAYS = 3650;
const MAX_EXTERNAL_LINKS = 50;
const MAX_EXTERNAL_LINK_LENGTH = 4096;
const MAX_EXTERNAL_SUB_URLS = 10;
const EXTERNAL_LINK_PATTERN =
  /^(vless|vmess|trojan|ss|ssr|socks|hysteria|hysteria2|hy2|tuic|wireguard|anytls):\/\/[!-~]+$/;

const GIB = 2 ** 30;
const MAX_TRAFFIC_GIB = 8_000_000; // keeps the byte count an exact JS integer

interface EditForm {
  username: string;
  status: User['status'];
  traffic_limit_gib: number | null;
  ip_limit: number | null;
  hwid_limit: number | null;
  /** Local time in the format of datetime-local; empty means never. */
  expire_at: string;
  grace_days: number | null;
  comment: string;
  squad_ids: string[];
  bound_host_ids: string[];
  telegram_id: number | null;
  is_free_plan: boolean;
  is_trusted: boolean;
  is_friend: boolean;
  is_non_paying: boolean;
  external_links: string[];
  external_sub_urls: string[];
}

/** Formats a time for an input of the type datetime-local, which has no time zone. */
function toLocalInput(time: string | null | undefined): string {
  if (!time) return '';
  const date = new Date(time);
  const pad = (value: number, length = 2) => String(value).padStart(length, '0');
  const day = `${pad(date.getFullYear(), 4)}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
  return `${day}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function toForm(user: User): EditForm {
  return {
    username: user.username,
    status: user.status,
    traffic_limit_gib: user.traffic_limit_bytes / GIB,
    ip_limit: user.ip_limit,
    hwid_limit: user.hwid_limit,
    expire_at: toLocalInput(user.expire_at),
    grace_days: user.grace_days ?? 0,
    comment: user.comment,
    squad_ids: user.squad_ids,
    bound_host_ids: user.bound_host_ids,
    telegram_id: user.telegram_id || null,
    is_free_plan: user.is_free_plan ?? false,
    is_trusted: user.is_trusted ?? false,
    is_friend: user.is_friend ?? false,
    is_non_paying: user.is_non_paying ?? false,
    external_links: user.external_links,
    external_sub_urls: user.external_sub_urls,
  };
}

/** Builds a request with the changed fields only. */
function changes(before: EditForm, after: EditForm): UpdateUserRequest {
  const { status } = after;
  const full: Record<keyof EditForm, UpdateUserRequest> = {
    username: { username: after.username },
    // The server derives the other states, so they cannot be chosen.
    status: status === 'active' || status === 'disabled' ? { status } : {},
    traffic_limit_gib: { traffic_limit_bytes: Math.round((after.traffic_limit_gib ?? 0) * GIB) },
    ip_limit: { ip_limit: after.ip_limit ?? 0 },
    hwid_limit: { hwid_limit: after.hwid_limit ?? 0 },
    expire_at: { expire_at: after.expire_at ? new Date(after.expire_at).toISOString() : null },
    grace_days: { grace_days: after.grace_days ?? 0 },
    comment: { comment: after.comment },
    squad_ids: { squad_ids: after.squad_ids },
    bound_host_ids: { bound_host_ids: after.bound_host_ids },
    telegram_id: { telegram_id: after.telegram_id ?? 0 },
    is_free_plan: { is_free_plan: after.is_free_plan },
    is_trusted: { is_trusted: after.is_trusted },
    is_friend: { is_friend: after.is_friend },
    is_non_paying: { is_non_paying: after.is_non_paying },
    external_links: { external_links: after.external_links },
    external_sub_urls: { external_sub_urls: after.external_sub_urls },
  };
  const changed = (Object.keys(full) as (keyof EditForm)[]).filter(
    (key) => JSON.stringify(before[key]) !== JSON.stringify(after[key]),
  );
  return Object.assign({}, ...changed.map((key) => full[key])) as UpdateUserRequest;
}

function linkListRule(t: Translate, max: number, isValid: (link: string) => boolean): FormRule {
  return {
    validator: async (_rule: unknown, links: string[] | undefined) => {
      const invalid = links?.find((link) => !isValid(link));
      if (invalid !== undefined) throw new Error(t('"{value}" is not a valid link', { value: invalid }));
      if (links && links.length > max) throw new Error(t('Use at most {max} links', { max }));
    },
  };
}

interface CredentialProps {
  label: string;
  value: string;
  warning: string;
  disabled: boolean;
  onRegenerate: () => Promise<void>;
}

function Credential({ label, value, warning, disabled, onRegenerate }: CredentialProps) {
  const { t } = useI18n();
  const regenerate = t('Regenerate: {label}', { label });
  return (
    <div>
      <Typography.Text type="secondary">{label}</Typography.Text>
      <Flex align="center" gap="small">
        <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
          {value}
        </Typography.Text>
        <Popconfirm
          title={regenerate}
          description={warning}
          okText={t('Regenerate')}
          okButtonProps={{ danger: true }}
          disabled={disabled}
          onConfirm={onRegenerate}
        >
          <Button size="small" icon={<ReloadOutlined />} aria-label={regenerate} disabled={disabled} />
        </Popconfirm>
      </Flex>
    </div>
  );
}

interface UserEditModalProps {
  /** The latest state of the user. Its changes do not touch the fields. */
  user: User;
  squads: Squad[] | undefined;
  hosts: Host[] | undefined;
  onClose: () => void;
  /** Called after every change, also while the dialog stays open. */
  onChanged: (user: User) => void;
}

/** Edits a user and closes itself after saving. */
export function UserEditModal({ user, squads, hosts, onClose, onChanged }: UserEditModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<EditForm>();
  const [initial] = useState(() => toForm(user));
  const [tab, setTab] = useState('general');
  const [busy, setBusy] = useState(false);

  const send = async (body: UpdateUserRequest): Promise<boolean> => {
    setBusy(true);
    try {
      const updated = await updateUser(user.id, body);
      message.success(t('Saved {name}', { name: updated.username }));
      onChanged(updated);
      return true;
    } catch (error) {
      message.error(errorMessage(error));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const submit = async (values: EditForm) => {
    const body = changes(initial, values);
    if (Object.keys(body).length === 0 || (await send(body))) onClose();
  };

  const applyBillingMode = (mode: 'paid' | 'free' | 'perpetual') => {
    if (mode === 'paid') {
      const currentExpire = form.getFieldValue('expire_at') as string | undefined;
      const nextExpire = currentExpire || toLocalInput(new Date(Date.now() + 30 * 86400 * 1000).toISOString());
      form.setFieldsValue({ is_free_plan: false, is_non_paying: false, expire_at: nextExpire });
    } else if (mode === 'free') {
      form.setFieldsValue({ is_free_plan: true, is_non_paying: false, expire_at: '' });
    } else {
      form.setFieldsValue({ is_free_plan: false, is_non_paying: true, expire_at: '' });
    }
  };

  const general = (
    <Row gutter={16}>
      <Col span={24} style={{ marginBottom: 12 }}>
        <Flex wrap align="center" gap="small">
          <Typography.Text type="secondary">{t('Billing mode')}:</Typography.Text>
          <Button size="small" onClick={() => applyBillingMode('paid')}>
            {t('Paid (30d)')}
          </Button>
          <Button size="small" onClick={() => applyBillingMode('free')}>
            {t('Free plan mode')}
          </Button>
          <Button size="small" onClick={() => applyBillingMode('perpetual')}>
            {t('Perpetual (non-paying)')}
          </Button>
        </Flex>
      </Col>
      <Col xs={24} md={12}>
        <Form.Item name="username" label={t('Username')} rules={plainNameRules(t, t('Username'))}>
          <Input autoComplete="off" />
        </Form.Item>
      </Col>
      <Col xs={24} md={12}>
        <Form.Item name="status" label={t('Status')}>
          <Select
            options={[
              { value: 'active', label: t('active') },
              { value: 'disabled', label: t('disabled') },
              // Only shown while it applies; it ends with a new term or limit.
              ...(initial.status === 'expired' || initial.status === 'limited'
                ? [{ value: initial.status, label: t(initial.status), disabled: true }]
                : []),
            ]}
          />
        </Form.Item>
      </Col>
      <Col xs={24} md={8}>
        <Form.Item name="traffic_limit_gib" label={t('Traffic limit (GiB)')} extra={t('0 means unlimited')}>
          <InputNumber min={0} max={MAX_TRAFFIC_GIB} style={{ width: '100%' }} />
        </Form.Item>
      </Col>
      <Col xs={12} md={8}>
        <Form.Item name="ip_limit" label={t('IP limit')} extra={t('0 means unlimited. Not enforced yet.')}>
          <InputNumber min={0} max={MAX_CONNECTIONS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
      </Col>
      <Col xs={12} md={8}>
        <Form.Item name="hwid_limit" label={t('HWID limit')} extra={t('0 means unlimited. Not enforced yet.')}>
          <InputNumber min={0} max={MAX_CONNECTIONS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
      </Col>
      <Col xs={24} md={8}>
        {/* A native input: the DatePicker needs dayjs, which is no dependency of this project. */}
        <Form.Item name="expire_at" label={t('Expires')} extra={t('Empty means never')}>
          <Input type="datetime-local" max="9999-12-30T23:59" allowClear />
        </Form.Item>
      </Col>
      <Col xs={12} md={8}>
        <Form.Item name="grace_days" label={t('Grace days')}>
          <InputNumber min={0} max={MAX_GRACE_DAYS} precision={0} style={{ width: '100%' }} />
        </Form.Item>
      </Col>
      <Col xs={12} md={8}>
        <Form.Item name="telegram_id" label="Telegram ID" extra={t('Empty removes the link')}>
          <InputNumber min={1} max={Number.MAX_SAFE_INTEGER} precision={0} controls={false} style={{ width: '100%' }} />
        </Form.Item>
      </Col>
      <Col span={24}>
        <Form.Item
          name="comment"
          label={t('Comment')}
          extra={t('Only admins see it')}
          rules={[{ max: MAX_COMMENT_LENGTH, message: t('Use at most {max} characters', { max: MAX_COMMENT_LENGTH }) }]}
        >
          <Input.TextArea autoSize={{ minRows: 1, maxRows: 5 }} />
        </Form.Item>
      </Col>
      <Col span={24}>
        <Form.Item name="squad_ids" label={t('Squads')}>
          <Select
            mode="multiple"
            allowClear
            disabled={!squads}
            showSearch={{ optionFilterProp: 'label' }}
            options={squads?.map(({ id, name }) => ({ value: id, label: name }))}
          />
        </Form.Item>
      </Col>
      <Col span={24}>
        <Form.Item
          name="bound_host_ids"
          label={t('Bound connections')}
          extra={t('Added to the connections of the squads; each appears only once.')}
        >
          <HostSelect hosts={hosts} />
        </Form.Item>
      </Col>
      {(
        [
          ['is_free_plan', t('Free')],
          ['is_trusted', t('Trusted')],
          ['is_friend', t('Friend')],
          ['is_non_paying', t('Non-Paying')],
        ] as const
      ).map(([name, label]) => (
        <Col key={name} xs={12} md={6}>
          <Form.Item name={name} label={label} valuePropName="checked">
            <Switch />
          </Form.Item>
        </Col>
      ))}
      {user.effective_is_trusted && !user.is_trusted && (
        <Col span={24}>
          <Alert type="info" showIcon title={t('The user is trusted through a squad already')} />
        </Col>
      )}
    </Row>
  );

  const credentials = (
    <Flex vertical gap="middle">
      <Typography.Text type="secondary">{t('The actions on this tab apply at once.')}</Typography.Text>
      <Credential
        label="UUID"
        value={user.vless_uuid}
        warning={t('Apps stop connecting until they have updated the subscription.')}
        disabled={busy}
        onRegenerate={async () => void (await send({ regenerate_uuid: true }))}
      />
      <Credential
        label={t('Subscription ID')}
        value={user.sub_token}
        warning={t('The old subscription link stops working at once. The user needs the new one.')}
        disabled={busy}
        onRegenerate={async () => void (await send({ regenerate_sub_token: true }))}
      />
      <Flex align="center" gap="middle" wrap>
        <span>
          {t('Traffic')}: {formatBytes(user.traffic_used_bytes)}
        </span>
        <Popconfirm
          title={t('Reset the traffic of {name}?', { name: user.username })}
          description={t('The used traffic moves to the history.')}
          okText={t('Reset')}
          disabled={busy}
          onConfirm={async () => void (await send({ reset_traffic: true }))}
        >
          <Button disabled={busy}>{t('Reset traffic')}</Button>
        </Popconfirm>
      </Flex>
    </Flex>
  );

  const links = (
    <>
      <Form.Item
        name="external_links"
        label={t('External links')}
        extra={t('Proxy links such as vless://, which are appended to the link list (SUB) of this user.')}
        rules={[
          linkListRule(
            t,
            MAX_EXTERNAL_LINKS,
            (link) => link.length <= MAX_EXTERNAL_LINK_LENGTH && EXTERNAL_LINK_PATTERN.test(link),
          ),
        ]}
      >
        {/* No comma as separator, because links may contain it. */}
        <Select mode="tags" open={false} allowClear tokenSeparators={[' ', '\n']} placeholder="vless://" />
      </Form.Item>
      <Form.Item
        name="external_sub_urls"
        label={t('External subscription URLs')}
        extra={t('A note for admins: the panel does not fetch them.')}
        rules={[linkListRule(t, MAX_EXTERNAL_SUB_URLS, isHttpsLink)]}
      >
        <Select mode="tags" open={false} allowClear tokenSeparators={[' ', '\n']} placeholder="https://" />
      </Form.Item>
    </>
  );

  return (
    <Modal
      open
      width={760}
      title={t('Edit user {name}', { name: user.username })}
      okText={t('Save')}
      confirmLoading={busy}
      onOk={() => form.submit()}
      onCancel={onClose}
      maskClosable={false}
    >
      <Form<EditForm>
        form={form}
        layout="vertical"
        initialValues={initial}
        onFinish={(values) => void submit(values)}
        // An error on a hidden tab would look as if the button did nothing.
        onFinishFailed={({ errorFields }) =>
          setTab(String(errorFields[0]?.name[0]).startsWith('external_') ? 'links' : 'general')
        }
      >
        <Tabs
          activeKey={tab}
          onChange={setTab}
          // Rendered from the start, because fields of an unopened tab would be missing in the values.
          items={[
            { key: 'general', label: t('General'), children: general, forceRender: true },
            { key: 'credentials', label: t('Credentials'), children: credentials },
            { key: 'links', label: t('Links'), children: links, forceRender: true },
          ]}
        />
      </Form>
    </Modal>
  );
}
