// Card for the per-app split tunneling of Android clients, which subscriptions send in a header.
//
// Data flow: the two fields belong to the subscription settings, which a PUT replaces as a whole.
// The card therefore reads the settings again right before saving and changes only its own fields,
// so that it cannot undo what another admin or tab has saved in the meantime.
import { Alert, App, Button, Card, Form, Radio, Select, Space } from 'antd';
import { useState } from 'react';
import { errorMessage, getSubSettings, updateSubSettings } from '../api/client';
import type { PerAppMode, SubSettings } from '../api/client';
import { useApi } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { LoadError } from './LoadError';

// Limits enforced by the API.
const MAX_PACKAGES = 500;
const MAX_PACKAGE_LENGTH = 255;
const PACKAGE_PATTERN = /^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$/;

// The API names the modes after what happens to the list, admins after the path of its apps.
const MODES: { value: PerAppMode; label: MessageKey }[] = [
  { value: 'off', label: 'Off' },
  { value: 'exclude', label: 'Direct: listed apps bypass the VPN' },
  { value: 'include', label: 'Proxy: only listed apps use the VPN' },
];

interface PerAppForm {
  per_app_mode: PerAppMode;
  per_app_packages: string[];
}

function toForm({ per_app_mode, per_app_packages }: SubSettings): PerAppForm {
  return { per_app_mode, per_app_packages };
}

function SplitTunnelingForm({ settings, onSaved }: { settings: SubSettings; onSaved: (saved: SubSettings) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const writable = canWrite(useSession());
  const [form] = Form.useForm<PerAppForm>();
  const [saving, setSaving] = useState(false);
  const mode = Form.useWatch('per_app_mode', form) ?? settings.per_app_mode;
  const packages = Form.useWatch('per_app_packages', form) ?? settings.per_app_packages;

  const submit = async (values: PerAppForm) => {
    setSaving(true);
    try {
      const current = await getSubSettings();
      const saved = await updateSubSettings({
        profile_title: current.profile_title,
        announce_text: current.announce_text ?? '',
        support_url: current.support_url ?? '',
        web_page_url: current.web_page_url ?? '',
        update_interval_hours: current.update_interval_hours,
        shuffle_enabled: current.shuffle_enabled,
        ...values,
      });
      form.setFieldsValue(toForm(saved)); // the server removes duplicates
      onSaved(saved);
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<PerAppForm>
      form={form}
      layout="vertical"
      disabled={!writable || saving}
      initialValues={toForm(settings)}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item name="per_app_mode" label={t('Mode')}>
        <Radio.Group>
          <Space orientation="vertical">
            {MODES.map(({ value, label }) => (
              <Radio key={value} value={value}>
                {t(label)}
              </Radio>
            ))}
          </Space>
        </Radio.Group>
      </Form.Item>
      <Form.Item
        name="per_app_packages"
        label={t('Android packages')}
        extra={t('Such as com.example.app. Separate several with commas, spaces or line breaks.')}
        rules={[
          {
            validator: async (_rule: unknown, names: string[] | undefined) => {
              const invalid = names?.find((name) => name.length > MAX_PACKAGE_LENGTH || !PACKAGE_PATTERN.test(name));
              if (invalid !== undefined) throw new Error(t('"{value}" is not a package name', { value: invalid }));
              if (names && names.length > MAX_PACKAGES) {
                throw new Error(t('Use at most {max} packages', { max: MAX_PACKAGES }));
              }
            },
          },
        ]}
      >
        <Select
          mode="tags"
          open={false}
          allowClear
          tokenSeparators={[',', ' ', '\n']}
          placeholder="com.example.app"
        />
      </Form.Item>
      {mode !== 'off' && packages.length === 0 && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 16 }}
          title={t('Without packages the mode has no effect')}
        />
      )}
      {/* The server drops an oversized include list completely: a cut one would let apps leave the
          tunnel without the user noticing. */}
      {mode === 'include' && packages.length > 0 && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          title={t('Keep this list short: if it does not fit into the response header (about 3 KB), it is not sent at all')}
        />
      )}
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Edits mode and package list, including the message if the settings cannot be loaded. */
export function SplitTunnelingCard() {
  const { t } = useI18n();
  const settings = useApi(getSubSettings);
  return (
    <>
      <LoadError what={t('subscription settings')} error={settings.error} onRetry={settings.reload} />
      <Card title={t('Per-app split tunneling')} loading={settings.loading && !settings.data}>
        {settings.data && <SplitTunnelingForm settings={settings.data} onSaved={settings.setData} />}
      </Card>
    </>
  );
}
