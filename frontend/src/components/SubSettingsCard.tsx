// Card with the global settings of all subscriptions, shown on the pages for subscriptions and for
// the settings of the panel.
//
// Data flow: the page owns the loaded settings and passes them in, because other changes, such as
// those of a routing preset, raise the data version that the card shows.
import { App, Button, Card, Col, Form, Input, InputNumber, Row, Space, Switch, Tag } from 'antd';
import { useState } from 'react';
import { errorMessage, updateSubSettings } from '../api/client';
import type { SubSettings } from '../api/client';
import type { ApiState } from '../hooks/useApi';
import { canWrite, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { MAX_NAME_LENGTH, httpsLinkRule, nameRules } from '../validation';
import { LoadError } from './LoadError';

// Limits enforced by the API.
const MAX_ANNOUNCE_LENGTH = 200;
const MAX_UPDATE_INTERVAL_HOURS = 168;

interface SettingsFormProps {
  settings: SubSettings;
  writable: boolean;
  onSaved: (settings: SubSettings) => void;
}

/**
 * Edits the settings. A later change of the settings prop does not touch the fields,
 * so a reload in the background cannot overwrite unsaved input.
 */
function SettingsForm({ settings, writable, onSaved }: SettingsFormProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<SubSettings>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: SubSettings) => {
    setSaving(true);
    try {
      const saved = await updateSubSettings({
        profile_title: values.profile_title,
        announce_text: values.announce_text ?? '',
        support_url: values.support_url ?? '',
        web_page_url: values.web_page_url ?? '',
        update_interval_hours: values.update_interval_hours,
        shuffle_enabled: values.shuffle_enabled,
      });
      form.setFieldsValue(saved);
      onSaved(saved);
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<SubSettings>
      form={form}
      layout="vertical"
      initialValues={settings}
      // Also locked while saving: the response replaces the fields and would
      // discard anything typed in the meantime.
      disabled={!writable || saving}
      onFinish={(values) => void submit(values)}
    >
      <Row gutter={16}>
        <Col xs={24} lg={12}>
          <Form.Item name="profile_title" label={t('Profile title')} rules={nameRules(t, t('Profile title'))}>
            <Input autoComplete="off" maxLength={MAX_NAME_LENGTH} />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item
            name="update_interval_hours"
            label={t('Update interval (hours)')}
            extra={t('How often clients fetch the subscription again')}
            rules={[{ required: true, message: t('Update interval is required') }]}
          >
            <InputNumber
              min={1}
              max={MAX_UPDATE_INTERVAL_HOURS}
              precision={0}
              style={{ width: '100%' }}
            />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item name="support_url" label={t('Support URL')} rules={[httpsLinkRule(t)]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
        <Col xs={24} lg={12}>
          <Form.Item name="web_page_url" label={t('Web page URL')} rules={[httpsLinkRule(t)]}>
            <Input autoComplete="off" placeholder="https://" />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name="announce_text"
        label={t('Announcement')}
        rules={[
          { max: MAX_ANNOUNCE_LENGTH, message: t('Use at most {max} characters', { max: MAX_ANNOUNCE_LENGTH }) },
        ]}
      >
        <Input.TextArea autoSize={{ minRows: 2, maxRows: 6 }} showCount />
      </Form.Item>
      <Form.Item
        name="shuffle_enabled"
        label={t('Shuffle hosts')}
        extra={t('Varies the order of hosts between users to spread the load')}
        valuePropName="checked"
      >
        <Switch />
      </Form.Item>
      <Space>
        <Button type="primary" htmlType="submit" loading={saving}>
          {t('Save')}
        </Button>
        {/* Not resetFields: that would restore the values from when the page opened. */}
        <Button onClick={() => form.setFieldsValue(settings)}>{t('Discard changes')}</Button>
      </Space>
    </Form>
  );
}

/** Card with the form, including the message if the settings cannot be loaded. */
export function SubSettingsCard({ settings }: { settings: ApiState<SubSettings> }) {
  const { t } = useI18n();
  const writable = canWrite(useSession());
  return (
    <>
      <LoadError what={t('subscription settings')} error={settings.error} onRetry={settings.reload} />
      <Card
        title={t('Subscription settings')}
        extra={settings.data && <Tag>{t('Data version {version}', { version: settings.data.data_version })}</Tag>}
        // Only for the first load: the placeholder replaces the form, and with it any
        // unsaved input.
        loading={settings.loading && !settings.data}
      >
        {settings.data && (
          <SettingsForm settings={settings.data} writable={writable} onSaved={(saved) => settings.setData(saved)} />
        )}
      </Card>
    </>
  );
}
