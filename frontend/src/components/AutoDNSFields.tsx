// Fields of the "Add node" form for an automatic subdomain.
//
// Data flow: the DNS settings decide whether the switch is offered and how it starts. While it is on,
// the API previews the next name for the chosen country. The preview reserves nothing; the name that
// counts is in the answer to creating the node. Admins who are limited to some nodes cannot read the
// settings, so for them a preview also tells whether names are available.
import { Form, Input, Switch } from 'antd';
import { useEffect, useState } from 'react';
import { ApiError, getDNSProvisioning, nextSubdomain } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isScoped, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { isIPAddress, isIPv4, textRule } from '../validation';
import { LoadError } from './LoadError';

interface NameDefaults {
  /** Whether a base domain is configured. */
  available: boolean;
  /** Whether new nodes get a name by default. */
  enabled: boolean;
}

async function defaultsFromSettings(signal: AbortSignal): Promise<NameDefaults> {
  const { base_domain: baseDomain, enabled } = await getDNSProvisioning(signal);
  return { available: baseDomain !== '', enabled };
}

async function defaultsFromPreview(): Promise<NameDefaults> {
  try {
    // Any valid country does: only the setting in the answer is used.
    return { available: true, enabled: (await nextSubdomain('US')).enabled };
  } catch (error) {
    // 409 means that there is no base domain.
    if (error instanceof ApiError && error.status === 409) return { available: false, enabled: false };
    throw error;
  }
}

/** Must be rendered inside of a form with a "country_code" field. */
export function AutoDNSFields() {
  const { t } = useI18n();
  const form = Form.useFormInstance();
  const settings = useApi(isScoped(useSession()) ? defaultsFromPreview : defaultsFromSettings);
  const enabled: boolean = Form.useWatch('auto_dns', form) ?? false;
  const country: string = Form.useWatch('country_code', form) ?? '';
  const [preview, setPreview] = useState('');

  useEffect(() => {
    setPreview('');
    if (!enabled || !/^[A-Za-z]{2}$/.test(country)) return undefined;
    // An answer for an earlier country must not replace the current one.
    let current = true;
    nextSubdomain(country).then(
      (name) => current && setPreview(name.fqdn),
      () => undefined, // only a preview: creating the node reports the same problem
    );
    return () => {
      current = false;
    };
  }, [enabled, country]);

  if (!settings.data) {
    return <LoadError what={t('the DNS settings')} error={settings.error} onRetry={settings.reload} />;
  }
  if (!settings.data.available) return null;
  return (
    <>
      <Form.Item
        name="auto_dns"
        label={t('Assign a subdomain automatically')}
        valuePropName="checked"
        initialValue={settings.data.enabled}
        extra={preview && t('Next name: {name}', { name: preview })}
      >
        <Switch />
      </Form.Item>
      {enabled && (
        <>
          <Form.Item
            name="ip"
            label={t('IPv4 address')}
            extra={t('For the DNS record. Without an address, create the record yourself.')}
            rules={[textRule((text) => isIPv4(text.trim()), t('Enter an IPv4 address'))]}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="ipv6"
            label={t('IPv6 address')}
            rules={[
              // The API takes no brackets here.
              textRule((text) => text.includes(':') && !text.includes('[') && isIPAddress(text.trim()), t('Enter an IPv6 address')),
            ]}
          >
            <Input autoComplete="off" />
          </Form.Item>
        </>
      )}
    </>
  );
}
