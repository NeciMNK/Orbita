// Card for the secret base paths of the panel and of subscription links.
//
// Data flow: the form holds the paths as typed; the previews and the request use them normalized.
// A new path of the panel applies at once, so this page has lost its API after saving: a dialog that
// cannot be dismissed then leads to the new address. Only owners may load the setting.
import { Alert, App, Button, Card, Col, Form, Input, Modal, Row, Space, Typography } from 'antd';
import { useState } from 'react';
import { PANEL_BASE_PATH, errorMessage, getPaths, getSubSettings, updatePaths } from '../api/client';
import type { PathSettings } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { DEFAULT_SUB_PATH, isBasePath, normalizeBasePath, randomBasePath } from '../paths';
import { textRule } from '../validation';
import { LoadError } from './LoadError';

/** Address of the panel below a base path. The hash opens this section again. */
function panelURL(path: string): string {
  return `${window.location.origin}${path}/#settings/panel`;
}

interface PathFieldProps {
  name: keyof PathSettings;
  label: string;
  extra: string;
  placeholder: string;
  disabled: boolean;
}

function PathField({ name, label, extra, placeholder, disabled }: PathFieldProps) {
  const { t } = useI18n();
  const form = Form.useFormInstance<PathSettings>();
  return (
    <Form.Item label={label} extra={extra} htmlFor={`paths_${name}`}>
      <Space.Compact block>
        <Form.Item
          name={name}
          noStyle
          dependencies={name === 'sub_base_path' ? ['panel_base_path'] : ['sub_base_path']}
          rules={[
            textRule(
              // "/" is the root, which only the panel can use.
              (text) => (name === 'panel_base_path' && text.trim() === '/') || isBasePath(text),
              t('Use 1-64 letters, digits, dashes or underscores; api, assets and health are reserved'),
            ),
            {
              validator: async () => {
                if (pathsOf(form.getFieldsValue()).panel_base_path === pathsOf(form.getFieldsValue()).sub_base_path) {
                  throw new Error(t('The two paths must differ'));
                }
              },
            },
          ]}
        >
          <Input autoComplete="off" spellCheck={false} placeholder={placeholder} />
        </Form.Item>
        <Button
          disabled={disabled}
          onClick={() => {
            form.setFieldValue(name, randomBasePath());
            void form.validateFields([name]).catch(() => undefined); // the field shows the message
          }}
        >
          {t('Generate random')}
        </Button>
      </Space.Compact>
    </Form.Item>
  );
}

/** Returns the values of the form the way the server stores them. */
function pathsOf(values: Partial<PathSettings>): PathSettings {
  return {
    panel_base_path: normalizeBasePath(values.panel_base_path ?? ''),
    sub_base_path: normalizeBasePath(values.sub_base_path ?? '') || DEFAULT_SUB_PATH,
  };
}

function PathsForm({ paths, onSaved }: { paths: PathSettings; onSaved: (paths: PathSettings) => void }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<PathSettings>();
  const subSettings = useApi(getSubSettings);
  const [saving, setSaving] = useState(false);
  const [movedTo, setMovedTo] = useState<string | null>(null);
  const preview = pathsOf({
    panel_base_path: Form.useWatch('panel_base_path', form) ?? paths.panel_base_path,
    sub_base_path: Form.useWatch('sub_base_path', form) ?? paths.sub_base_path,
  });
  // The panel may not know its subscription address; the path is still worth showing.
  const subHost = subSettings.data?.public_url || 'https://…';

  const submit = async (values: PathSettings) => {
    setSaving(true);
    try {
      const saved = await updatePaths(pathsOf(values));
      form.setFieldsValue(saved);
      onSaved(saved);
      // Compared with the address of this page and not with the loaded value, which another
      // owner may have changed in the meantime.
      if (saved.panel_base_path !== PANEL_BASE_PATH) setMovedTo(panelURL(saved.panel_base_path));
      else message.success(t('Secret paths saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <>
      <Form<PathSettings>
        form={form}
        name="paths"
        layout="vertical"
        disabled={saving}
        initialValues={paths}
        onFinish={(values) => void submit(values)}
      >
        <Row gutter={16}>
          <Col xs={24} lg={12}>
            <PathField
              name="panel_base_path"
              label={t('Panel base path')}
              extra={t('Empty = root (/). With a path, all other addresses of the panel answer 404.')}
              placeholder="/"
              disabled={saving}
            />
          </Col>
          <Col xs={24} lg={12}>
            <PathField
              name="sub_base_path"
              label={t('Subscription base path')}
              extra={t('Default: /sub. Links that were already handed out stop working after a change.')}
              placeholder={DEFAULT_SUB_PATH}
              disabled={saving}
            />
          </Col>
        </Row>
        <Typography.Paragraph>
          {t('Panel URL')}:{' '}
          <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
            {`${window.location.origin}${preview.panel_base_path}/`}
          </Typography.Text>
          <br />
          {t('Subscription URL')}:{' '}
          <Typography.Text code style={{ overflowWrap: 'anywhere' }}>
            {`${subHost}${preview.sub_base_path}/{token}`}
          </Typography.Text>
        </Typography.Paragraph>
        <Button type="primary" htmlType="submit" loading={saving}>
          {t('Save')}
        </Button>
      </Form>
      <Modal
        open={movedTo !== null}
        title={t('The panel has a new address')}
        // Nothing on the old page works any more, so the only way out is the new address.
        closable={false}
        keyboard={false}
        mask={{ closable: false }}
        footer={
          <Button type="primary" href={movedTo ?? undefined}>
            {t('Open the panel at the new address')}
          </Button>
        }
      >
        <Typography.Paragraph>{t('Save this address now. The old one answers 404 from now on.')}</Typography.Paragraph>
        <Typography.Paragraph>
          <Typography.Link href={movedTo ?? undefined} copyable={{ text: movedTo ?? '' }} style={{ overflowWrap: 'anywhere' }}>
            {movedTo}
          </Typography.Link>
        </Typography.Paragraph>
        <Alert
          type="warning"
          showIcon
          title={t('Create install commands for nodes and masters again. On masters that have joined this panel, change leader_url in cluster.json and restart them.')}
        />
      </Modal>
    </>
  );
}

/** Card with the paths, including the message if they cannot be loaded. Show it to owners only. */
export function SecretPathsCard() {
  const { t } = useI18n();
  const paths = useApi(getPaths);
  return (
    <>
      <LoadError what={t('the secret paths')} error={paths.error} onRetry={paths.reload} />
      <Card title={t('Secret paths')} loading={!paths.data && paths.loading}>
        <Typography.Paragraph type="secondary">
          {t('Random paths hide the panel and the subscriptions from scanners. Changes apply at once. Adjust your own reverse proxy if it forwards only /sub/.')}
        </Typography.Paragraph>
        {paths.data && <PathsForm paths={paths.data} onSaved={paths.setData} />}
      </Card>
    </>
  );
}
