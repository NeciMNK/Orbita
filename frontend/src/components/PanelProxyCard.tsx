// Card for the outbound proxy and the egress bridge, through which the panel itself reaches the
// certificate authority, Cloudflare, Telegram and GitHub.
//
// Data flow: the setting is polled for the live state of the bridge. The form takes its values only
// when it opens, so that an update cannot overwrite what the owner is typing. The API masks the
// password and enforces that only owners save.
import { App, Button, Card, Form, Input, Select, Switch, Typography } from 'antd';
import { useState } from 'react';
import { errorMessage, getProxyConfig, updateProxyConfig } from '../api/client';
import type { ProxyConfig, ProxyStatus } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { textRule } from '../validation';
import { BridgeStatusTag } from './BridgeStatusTag';
import { LoadError } from './LoadError';

const MAX_NO_PROXY = 100; // enforced by the API
const POLL_MS = 10_000;

function ProxyForm({ config, onSaved }: { config: ProxyStatus; onSaved: (config: ProxyStatus) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [form] = Form.useForm<ProxyConfig>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled', form) ?? config.enabled;

  const submit = async (values: ProxyConfig) => {
    setSaving(true);
    try {
      const saved = await updateProxyConfig(values);
      // Shows the normalized values and replaces a typed password by its mask.
      form.setFieldsValue(saved);
      onSaved(saved);
      message.success(t('Outbound proxy saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<ProxyConfig>
      form={form}
      layout="vertical"
      disabled={!owner || saving}
      initialValues={config}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item name="enabled" label={t('Use a proxy')} valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item
        name="url"
        label={t('Proxy URL')}
        extra={t('http, https, socks5 or socks5h. A saved password is shown as ***; type it again if you change the URL.')}
        rules={[
          { required: enabled, message: t('Proxy URL is required') },
          textRule((text) => /^(https?|socks5h?):\/\/\S+$/i.test(text), t('Enter a URL such as socks5h://127.0.0.1:1080')),
        ]}
      >
        <Input autoComplete="off" placeholder="socks5h://user:password@127.0.0.1:1080" />
      </Form.Item>
      <Form.Item
        name="no_proxy"
        label={t('Reached directly')}
        extra={t('Host names including their subdomains, IP addresses and CIDRs. Loopback and private networks never use the proxy.')}
      >
        <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_NO_PROXY} />
      </Form.Item>
      <Form.Item
        name="auto_egress_bridge"
        label={t('Automatic tunnel of the panel (`panel-tech`)')}
        extra={t('For servers on which Telegram is blocked: the Telegram bot then connects through a healthy node in another network and changes the node by itself. The technical account panel-tech does not appear among the users.')}
        valuePropName="checked"
      >
        <Switch />
      </Form.Item>
      <Form.Item label={t('State of the tunnel')}>
        <BridgeStatusTag proxy={config} />
      </Form.Item>
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Card with the proxy settings, including the message if they cannot be loaded. */
export function PanelProxyCard() {
  const { t } = useI18n();
  const proxy = useApi(getProxyConfig, POLL_MS);
  return (
    <>
      <LoadError what={t('the outbound proxy')} error={proxy.error} onRetry={proxy.reload} />
      <Card title={t('Panel outbound proxy')} loading={!proxy.data && proxy.loading}>
        <Typography.Paragraph type="secondary">
          {t('Carries the requests of the panel itself to Let’s Encrypt, Cloudflare, Telegram and GitHub. Traffic of VPN users is not affected.')}
        </Typography.Paragraph>
        {proxy.data && <ProxyForm config={proxy.data} onSaved={proxy.setData} />}
      </Card>
    </>
  );
}
