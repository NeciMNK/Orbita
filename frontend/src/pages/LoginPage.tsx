// Login form, shown by App while there is no session. The session itself lives in
// an HttpOnly cookie set by the API; this page never sees or stores it.
import { Alert, Button, Card, Flex, Form, Input } from 'antd';
import { useState } from 'react';
import { errorMessage, login } from '../api/client';
import type { LoginRequest, Session } from '../api/client';
import { OrbitaLogo } from '../components/OrbitaLogo';
import { useI18n } from '../i18n';

interface LoginPageProps {
  onLogin: (session: Session) => void;
}

export function LoginPage({ onLogin }: LoginPageProps) {
  const { t } = useI18n();
  const [form] = Form.useForm<LoginRequest>();
  const [error, setError] = useState<string | undefined>(undefined);
  const [submitting, setSubmitting] = useState(false);

  const submit = async (values: LoginRequest) => {
    setSubmitting(true);
    setError(undefined);
    try {
      onLogin(await login({ ...values, totp_code: values.totp_code ?? '' }));
    } catch (cause) {
      setError(errorMessage(cause));
      // Each code works only once, so the next attempt needs a new one.
      form.resetFields(['totp_code']);
      setSubmitting(false);
    }
  };

  return (
    <Flex align="center" justify="center" style={{ minHeight: '100vh', padding: 16 }}>
      <Card style={{ width: '100%', maxWidth: 380 }}>
        <Flex justify="center" style={{ marginBottom: 24 }}>
          <OrbitaLogo size={48} wordmark />
        </Flex>
        <Form<LoginRequest>
          form={form}
          layout="vertical"
          requiredMark={false}
          onFinish={(values) => void submit(values)}
        >
          <Form.Item
            name="username"
            label={t('Username')}
            rules={[{ required: true, message: t('Username is required') }]}
          >
            <Input autoFocus autoComplete="username" />
          </Form.Item>
          <Form.Item
            name="password"
            label={t('Password')}
            rules={[{ required: true, message: t('Password is required') }]}
          >
            <Input.Password autoComplete="current-password" />
          </Form.Item>
          {/* Always shown: the API does not reveal whether an account uses 2FA. */}
          <Form.Item
            name="totp_code"
            label={t('Two-factor code')}
            extra={t('Only if two-factor authentication is enabled')}
            rules={[{ pattern: /^\d{6}$/, message: t('The code has 6 digits') }]}
          >
            <Input inputMode="numeric" maxLength={6} autoComplete="one-time-code" />
          </Form.Item>
          {error !== undefined && (
            <Alert type="error" showIcon title={error} style={{ marginBottom: 16 }} />
          )}
          <Button type="primary" htmlType="submit" block loading={submitting}>
            {t('Log in')}
          </Button>
        </Form>
      </Card>
    </Flex>
  );
}
