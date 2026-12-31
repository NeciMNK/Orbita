// Card about the logged-in admin: name, role, end of the session and how the account is protected.
//
// Boundary: accounts are configured on the server, and the API does not tell whether two-factor
// authentication is on. The card says so instead of guessing.
import { Alert, Button, Card, Descriptions, Flex, Tag } from 'antd';
import { navigate } from '../hooks/useHash';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';

/** Shows the current session; there is nothing to edit. */
export function AccountCard() {
  const { t, tx, locale } = useI18n();
  const session = useSession();
  return (
    <Card
      title={t('Account')}
      extra={canWrite(session) && <Button onClick={() => navigate('audit-logs')}>{t('Audit Logs')}</Button>}
    >
      <Flex vertical gap="middle">
        <Descriptions
          column={1}
          items={[
            { key: 'username', label: t('Username'), children: session.username },
            { key: 'role', label: t('Role'), children: <Tag>{tx(session.role)}</Tag> },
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
        <Alert
          type="info"
          showIcon
          title={t('Two-factor authentication')}
          description={t('It is on if ORBITA_ADMIN_TOTP_SECRET is set on the server. The API does not report its state; the login then asks for a 6-digit code.')}
        />
      </Flex>
    </Card>
  );
}
