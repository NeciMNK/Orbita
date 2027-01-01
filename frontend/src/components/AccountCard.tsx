// Card about the logged-in admin: name, role, end of the session, and the second factor. Owners also
// see the card with all admin accounts below it.
//
// Data flow: the state of 2FA is loaded from /auth/totp. Enabling has two steps: the server creates
// a pending secret, and a code from the authenticator app then turns it on.
//
// Boundary: the secret exists here only while the setup modal is open. A secret set with
// ORBITA_ADMIN_TOTP_SECRET belongs to the server, so the panel cannot turn that one off.
import { App, Button, Card, Descriptions, Flex, Form, Input, Modal, QRCode, Space, Tag, Typography } from 'antd';
import { useState } from 'react';
import { disableTOTP, enableTOTP, errorMessage, getTOTP, setupTOTP } from '../api/client';
import type { TOTPSetup, TOTPStatus } from '../api/client';
import { useApi } from '../hooks/useApi';
import { navigate } from '../hooks/useHash';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { totpCodeRules } from '../validation';
import { AdminAccountsCard } from './AdminAccountsCard';
import { LoadError } from './LoadError';

interface CodeFormProps {
  /** Sends the code; a rejection is shown as a message. */
  send: (code: string) => Promise<TOTPStatus>;
  onDone: (status: TOTPStatus) => void;
}

/** State of a form with a single 6-digit code, shared by both modals. */
function useCodeForm({ send, onDone }: CodeFormProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<{ code: string }>();
  const [saving, setSaving] = useState(false);

  const submit = async (code: string) => {
    setSaving(true);
    try {
      onDone(await send(code));
    } catch (error) {
      message.error(errorMessage(error));
      // Each code works only once, so the next attempt needs a new one.
      form.resetFields();
      setSaving(false);
    }
  };

  const node = (
    <Form form={form} layout="vertical" style={{ width: '100%' }} onFinish={({ code }) => void submit(code)}>
      <Form.Item name="code" label={t('Two-factor code')} rules={totpCodeRules(t)}>
        <Input autoFocus inputMode="numeric" maxLength={6} autoComplete="one-time-code" />
      </Form.Item>
    </Form>
  );
  return { node, saving, submit: form.submit };
}

interface SetupModalProps {
  setup: TOTPSetup;
  onClose: () => void;
  onDone: (status: TOTPStatus) => void;
}

function SetupModal({ setup, onClose, onDone }: SetupModalProps) {
  const { t } = useI18n();
  const code = useCodeForm({ send: enableTOTP, onDone });
  return (
    <Modal
      open
      title={t('Enable 2FA')}
      okText={t('Confirm and enable')}
      confirmLoading={code.saving}
      onOk={code.submit}
      onCancel={onClose}
      maskClosable={false}
    >
      <Flex vertical align="center" gap="middle">
        <Typography.Text>
          {t('Scan the QR code with an authenticator app, or enter the key by hand. Then type the code that the app shows.')}
        </Typography.Text>
        {/* Dark on white whatever the theme is: many scanners cannot read inverted codes. */}
        <QRCode value={setup.otpauth_uri} size={220} color="#000" bgColor="#fff" />
        <Flex vertical align="center">
          <Typography.Text type="secondary">{t('Secret key')}</Typography.Text>
          <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
            {setup.secret}
          </Typography.Text>
        </Flex>
        <Typography.Text type="secondary">
          {t('Keep the key in a safe place: it is not shown again.')}
        </Typography.Text>
        {code.node}
      </Flex>
    </Modal>
  );
}

function DisableModal({ onClose, onDone }: Omit<SetupModalProps, 'setup'>) {
  const { t } = useI18n();
  const code = useCodeForm({ send: (value) => disableTOTP({ code: value }), onDone });
  return (
    <Modal
      open
      title={t('Disable 2FA')}
      okText={t('Disable 2FA')}
      okButtonProps={{ danger: true }}
      confirmLoading={code.saving}
      onOk={code.submit}
      onCancel={onClose}
    >
      <Typography.Paragraph>
        {t('The password alone will then be enough to log in. Confirm with a code from the authenticator app.')}
      </Typography.Paragraph>
      {code.node}
    </Modal>
  );
}

/** Badge and actions for the second factor of the own account; any role may change it. */
function TwoFactor() {
  const { t } = useI18n();
  const { message } = App.useApp();
  const totp = useApi(getTOTP);
  const [setup, setSetup] = useState<TOTPSetup | null>(null);
  const [starting, setStarting] = useState(false);
  const [disabling, setDisabling] = useState(false);

  const start = async () => {
    setStarting(true);
    try {
      setSetup(await setupTOTP());
    } catch (error) {
      message.error(errorMessage(error));
      totp.reload(); // it may have been enabled in another tab
    } finally {
      setStarting(false);
    }
  };

  const done = (status: TOTPStatus) => {
    totp.setData(status);
    setSetup(null);
    setDisabling(false);
    message.success(status.enabled ? t('Two-factor authentication is on') : t('Two-factor authentication is off'));
  };

  const status = totp.data;
  if (!status) {
    return totp.error === undefined ? (
      '…'
    ) : (
      <LoadError what={t('the state of 2FA')} error={totp.error} onRetry={totp.reload} />
    );
  }
  return (
    <Flex vertical gap="small">
      <Space wrap>
        <Tag color={status.enabled ? 'success' : 'default'}>{status.enabled ? t('2FA is on') : t('2FA is off')}</Tag>
        {!status.enabled && (
          <Button type="primary" size="small" loading={starting} onClick={() => void start()}>
            {t('Enable 2FA')}
          </Button>
        )}
        {status.source === 'store' && (
          <Button danger size="small" onClick={() => setDisabling(true)}>
            {t('Disable 2FA')}
          </Button>
        )}
      </Space>
      {status.source === 'env' && (
        <Typography.Text type="secondary">
          {t('Set by ORBITA_ADMIN_TOTP_SECRET. It can only be turned off on the server.')}
        </Typography.Text>
      )}
      {setup && <SetupModal setup={setup} onClose={() => setSetup(null)} onDone={done} />}
      {disabling && <DisableModal onClose={() => setDisabling(false)} onDone={done} />}
    </Flex>
  );
}

function OwnAccountCard() {
  const { t, tx, locale } = useI18n();
  const session = useSession();
  return (
    <Card
      title={t('Account')}
      extra={canWrite(session) && <Button onClick={() => navigate('audit-logs')}>{t('Audit Logs')}</Button>}
    >
      <Descriptions
        column={1}
        items={[
          { key: 'username', label: t('Username'), children: session.username },
          { key: 'role', label: t('Role'), children: <Tag>{tx(session.role)}</Tag> },
          { key: 'totp', label: t('Two-factor authentication'), children: <TwoFactor /> },
          {
            key: 'expires',
            label: t('Session ends'),
            children: new Date(session.expires_at).toLocaleString(locale),
          },
          {
            key: 'cookie',
            label: t('Session protection'),
            children: t('The cookie is limited to this host, changes need a CSRF token, and login attempts are rate-limited.'),
          },
        ]}
      />
    </Card>
  );
}

/** Shows the current session with its second factor and, for owners, all admin accounts. */
export function AccountCard() {
  const owner = isOwner(useSession());
  return (
    <Flex vertical gap="middle">
      <OwnAccountCard />
      {owner && <AdminAccountsCard />}
    </Flex>
  );
}
