// Card for the automatic subdomains of new nodes.
//
// Data flow: the form is filled once from the API and after each save. The API never returns the
// token, only whether one is stored; an empty field therefore keeps it. Only owners may save, which
// the API enforces.
import { App, Button, Card, Form, Input, Select, Switch, Typography } from 'antd';
import { useState } from 'react';
import { errorMessage, getDNSProvisioning, updateDNSProvisioning } from '../api/client';
import type { DNSProvisioning, UpdateDNSProvisioningRequest } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { isFQDN, textRule } from '../validation';
import { LoadError } from './LoadError';

const DEFAULT_TEMPLATE = '{cc}-node-{n}';

interface DNSFormProps {
  settings: DNSProvisioning;
  onSaved: (settings: DNSProvisioning) => void;
}

function DNSForm({ settings, onSaved }: DNSFormProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [form] = Form.useForm<UpdateDNSProvisioningRequest>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled', form) ?? settings.enabled;
  const provider = Form.useWatch('provider', form) ?? settings.provider;
  const trim = (value: string) => value.trim();

  const submit = async (values: UpdateDNSProvisioningRequest) => {
    setSaving(true);
    try {
      const saved = await updateDNSProvisioning({
        ...values,
        // Hidden fields are not part of the values, but a PUT replaces everything.
        zone_id: values.zone_id ?? settings.zone_id,
        proxied: values.proxied ?? settings.proxied,
        // Without a provider nothing needs the credential any more.
        api_token: values.provider === '' ? '' : values.api_token || undefined,
      });
      form.setFieldsValue({ ...saved, api_token: '' });
      onSaved(saved);
      message.success(t('DNS settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<UpdateDNSProvisioningRequest>
      form={form}
      layout="vertical"
      disabled={!owner || saving}
      initialValues={settings}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item
        name="enabled"
        label={t('Assign by default')}
        valuePropName="checked"
        extra={t('New nodes with a country get a name unless you switch it off for the node.')}
      >
        <Switch />
      </Form.Item>
      <Form.Item
        name="base_domain"
        label={t('Base domain')}
        rules={[
          { required: enabled, message: t('Base domain is required') },
          textRule(isFQDN, t('Enter a full domain name')),
        ]}
        normalize={trim}
      >
        <Input autoComplete="off" placeholder="example.com" />
      </Form.Item>
      <Form.Item
        name="subdomain_template"
        label={t('Subdomain template')}
        extra={t('{cc} is the country code, {n} the smallest free number')}
        rules={[textRule((text) => text.split('{n}').length === 2, t('Must contain {n} exactly once'))]}
        normalize={trim}
      >
        <Input autoComplete="off" placeholder={DEFAULT_TEMPLATE} />
      </Form.Item>
      <Form.Item
        name="provider"
        label={t('DNS provider')}
        extra={provider === '' && settings.api_token_set && t('Saving without a provider removes the stored API token.')}
      >
        <Select
          options={[
            { value: '', label: t('None (names only)') },
            { value: 'cloudflare', label: 'Cloudflare' },
          ]}
        />
      </Form.Item>
      {provider === 'cloudflare' && (
        <>
          <Form.Item
            name="zone_id"
            label={t('Cloudflare zone ID')}
            rules={[{ pattern: /^[0-9a-f]{32}$/, message: t('Enter 32 lower-case hexadecimal digits') }]}
            normalize={trim}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="api_token"
            label={t('Cloudflare API token')}
            extra={
              settings.api_token_set
                ? t('API token is stored. Leave empty to keep it.')
                : t('Needs permission to edit DNS records of the zone. It is stored on the server and never shown again.')
            }
            normalize={trim}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item
            name="proxied"
            label={t('Proxy through Cloudflare')}
            valuePropName="checked"
            extra={t('Usually off: the proxy passes only HTTP, so most VPN protocols stop working.')}
          >
            <Switch />
          </Form.Item>
        </>
      )}
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Card with the settings, including the message if they cannot be loaded. */
export function DNSProvisioningCard() {
  const { t } = useI18n();
  const settings = useApi(getDNSProvisioning);
  return (
    <>
      <LoadError what={t('the DNS settings')} error={settings.error} onRetry={settings.reload} />
      <Card title={t('Automatic subdomains')} loading={!settings.data && settings.loading}>
        <Typography.Paragraph type="secondary">
          {t('New nodes get the next free name of their country, such as de-node-1, de-node-2. With a DNS provider, their records are created too.')}
        </Typography.Paragraph>
        {settings.data && <DNSForm settings={settings.data} onSaved={settings.setData} />}
      </Card>
    </>
  );
}
