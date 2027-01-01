// Editor of the alerts about nodes: thresholds, exceptions for single nodes, and which alerts also
// go to clients.
//
// Data flow: the configuration is loaded once, edited as a whole in one form and replaced with
// PUT /alerts/config. The form holds the overrides as a list, as a form cannot edit an object keyed
// by node ID. Nodes, squads and users are loaded for their names alone.
//
// Boundary: only owners may save; for others the same form is read-only.
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons';
import { App, Button, Card, Col, Divider, Flex, Form, InputNumber, Row, Select, Space, Typography } from 'antd';
import { useState } from 'react';
import { errorMessage, getAlertConfig, listNodes, listSquads, listUsers, updateAlertConfig } from '../api/client';
import type { AlertConfig, AlertRoute, AlertThresholds } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { LoadError } from './LoadError';

// Limits enforced by the API.
const MAX_SECONDS = 86_400;
const MAX_ROUTES = 100;

const EVENTS: { value: string; label: MessageKey }[] = [
  { value: 'node.down', label: 'Node is down' },
  { value: 'node.up', label: 'Node is back' },
  { value: 'node.isolated', label: 'Node is isolated' },
  { value: 'node.cpu_high', label: 'High CPU load' },
  { value: 'node.ram_high', label: 'High RAM usage' },
  { value: 'speed_drop', label: 'Speed drop' },
];

interface Option {
  value: string;
  label: string;
}

interface AlertForm extends Omit<AlertConfig, 'nodes'> {
  nodes: (AlertThresholds & { node_id: string })[];
}

function toForm({ nodes, ...rest }: AlertConfig): AlertForm {
  return { ...rest, nodes: Object.entries(nodes).map(([node_id, thresholds]) => ({ node_id, ...thresholds })) };
}

function toConfig({ nodes, routes, ...rest }: AlertForm): AlertConfig {
  return {
    ...rest,
    nodes: Object.fromEntries(nodes.map(({ node_id, ...thresholds }) => [node_id, thresholds])),
    // A new route has no value for a list that was never opened.
    routes: routes.map(({ events, squad_ids, user_ids }) => ({
      events,
      squad_ids: squad_ids ?? [],
      user_ids: user_ids ?? [],
    })),
  };
}

interface NumberFieldProps {
  name: string | (string | number)[];
  label: string;
  suffix: string;
  min: number;
  max: number;
}

function NumberField({ name, label, suffix, min, max }: NumberFieldProps) {
  const { t } = useI18n();
  return (
    <Form.Item name={name} label={label} rules={[{ required: true, message: t('Required: {label}', { label }) }]}>
      <InputNumber
        min={min}
        max={max}
        precision={suffix === '%' ? undefined : 0}
        suffix={suffix}
        style={{ width: '100%' }}
      />
    </Form.Item>
  );
}

/** The three limits of a node. The path leads to the object that contains them. */
function ThresholdFields({ path }: { path: (string | number)[] }) {
  const { t } = useI18n();
  return (
    <>
      <Col xs={24} md={6}>
        <NumberField name={[...path, 'cpu_percent']} label={t('CPU')} suffix="%" min={0} max={100} />
      </Col>
      <Col xs={24} md={6}>
        <NumberField name={[...path, 'ram_percent']} label={t('RAM')} suffix="%" min={0} max={100} />
      </Col>
      <Col xs={24} md={5}>
        <NumberField name={[...path, 'hold_seconds']} label={t('Must last')} suffix={t('s')} min={0} max={MAX_SECONDS} />
      </Col>
    </>
  );
}

interface EditorProps {
  config: AlertConfig;
  nodes: Option[];
  squads: Option[];
  users: Option[];
  onSaved: (config: AlertConfig) => void;
}

/** A later change of the config prop does not touch the fields, so it cannot overwrite input. */
function Editor({ config, nodes, squads, users, onSaved }: EditorProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const writable = isOwner(useSession());
  const [form] = Form.useForm<AlertForm>();
  const [saving, setSaving] = useState(false);
  const locked = !writable || saving;

  const submit = async (values: AlertForm) => {
    setSaving(true);
    try {
      const saved = await updateAlertConfig(toConfig(values));
      form.setFieldsValue(toForm(saved));
      onSaved(saved);
      message.success(t('Settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  const removeButton = (label: string, onClick: () => void) => (
    <Button danger icon={<DeleteOutlined />} aria-label={label} title={label} onClick={onClick} />
  );

  return (
    <Form<AlertForm>
      form={form}
      layout="vertical"
      initialValues={toForm(config)}
      // Also locked while saving, as the response replaces the fields.
      disabled={locked}
      onFinish={(values) => void submit(values)}
    >
      <Row gutter={16}>
        <ThresholdFields path={['default']} />
      </Row>
      <Row gutter={16}>
        <Col xs={24} md={6}>
          <NumberField name="speed_drop_percent" label={t('Speed drop')} suffix="%" min={1} max={100} />
        </Col>
        <Col xs={24} md={6}>
          <NumberField name="speed_recheck_seconds" label={t('Speed recheck after')} suffix={t('s')} min={1} max={MAX_SECONDS} />
        </Col>
      </Row>
      <Typography.Text type="secondary">{t('0% turns the CPU or RAM alert off.')}</Typography.Text>

      <Divider titlePlacement="start">{t('Nodes with their own thresholds')}</Divider>
      <Form.List name="nodes">
        {(fields, { add, remove }) => (
          <>
            {fields.map(({ key, name }) => (
              <Row key={key} gutter={16}>
                <Col xs={24} md={6}>
                  <Form.Item
                    name={[name, 'node_id']}
                    label={t('Node')}
                    rules={[
                      { required: true, message: t('Required: {label}', { label: t('Node') }) },
                      {
                        // The API stores one entry per node, so a second one would silently win.
                        validator: async (_rule: unknown, id: unknown) => {
                          const rows = form.getFieldValue('nodes') as (Partial<AlertForm['nodes'][number]> | undefined)[];
                          if (id && rows.filter((row) => row?.node_id === id).length > 1) {
                            throw new Error(t('This node is already in the list'));
                          }
                        },
                      },
                    ]}
                  >
                    <Select showSearch={{ optionFilterProp: 'label' }} options={nodes} />
                  </Form.Item>
                </Col>
                <ThresholdFields path={[name]} />
                <Col xs={24} md={1}>
                  <Form.Item label=" " colon={false}>
                    {removeButton(t('Delete the node thresholds'), () => remove(name))}
                  </Form.Item>
                </Col>
              </Row>
            ))}
            <Button
              icon={<PlusOutlined />}
              // Starts from the general limits, including those not saved yet.
              onClick={() => add({ ...(form.getFieldValue('default') as AlertThresholds) })}
            >
              {t('Add a node')}
            </Button>
          </>
        )}
      </Form.List>

      <Divider titlePlacement="start">{t('Alerts for clients')}</Divider>
      <Typography.Paragraph type="secondary">
        {t('Admins get every alert through the Telegram bot. The routes below also send some of them to clients.')}
      </Typography.Paragraph>
      <Form.List name="routes">
        {(fields, { add, remove }) => (
          <>
            {fields.length === 0 && (
              <Typography.Paragraph>{t('No routes: only admins get alerts')}</Typography.Paragraph>
            )}
            {fields.map(({ key, name }) => (
              <Row key={key} gutter={16}>
                <Col xs={24} md={8}>
                  <Form.Item
                    name={[name, 'events']}
                    label={t('Events')}
                    rules={[{ required: true, type: 'array', min: 1, message: t('Select at least one event') }]}
                  >
                    <Select mode="multiple" options={EVENTS.map(({ value, label }) => ({ value, label: t(label) }))} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={7}>
                  <Form.Item
                    name={[name, 'squad_ids']}
                    label={t('Squads')}
                    dependencies={[['routes', name, 'user_ids']]}
                    rules={[
                      {
                        validator: async () => {
                          const route = form.getFieldValue(['routes', name]) as Partial<AlertRoute> | undefined;
                          if (!route?.squad_ids?.length && !route?.user_ids?.length) {
                            throw new Error(t('Select at least one squad or user'));
                          }
                        },
                      },
                    ]}
                  >
                    <Select mode="multiple" showSearch={{ optionFilterProp: 'label' }} options={squads} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={7}>
                  <Form.Item name={[name, 'user_ids']} label={t('Users')}>
                    <Select mode="multiple" showSearch={{ optionFilterProp: 'label' }} options={users} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={1}>
                  <Form.Item label=" " colon={false}>
                    {removeButton(t('Delete the route'), () => remove(name))}
                  </Form.Item>
                </Col>
              </Row>
            ))}
            <Button
              icon={<PlusOutlined />}
              disabled={locked || fields.length >= MAX_ROUTES}
              onClick={() => add({ events: [], squad_ids: [], user_ids: [] })}
            >
              {t('Add a route')}
            </Button>
          </>
        )}
      </Form.List>

      <Divider />
      {writable ? (
        <Space>
          <Button type="primary" htmlType="submit" loading={saving}>
            {t('Save')}
          </Button>
          <Button onClick={() => form.setFieldsValue(toForm(config))}>{t('Discard changes')}</Button>
        </Space>
      ) : (
        <Typography.Text type="secondary">{t('Only owners can change these settings')}</Typography.Text>
      )}
    </Form>
  );
}

/** Loads the alert configuration and everything it refers to, and shows the editor. */
export function AlertRoutingCard() {
  const { t } = useI18n();
  const config = useApi(getAlertConfig);
  const nodes = useApi(listNodes);
  const squads = useApi(listSquads);
  const users = useApi(listUsers);
  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the alert settings')} error={config.error} onRetry={config.reload} />
      {/* Without these lists the form still works, but shows IDs instead of names. */}
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <Card title={t('Alert routing')} loading={config.loading && !config.data}>
        {config.data && (
          <Editor
            config={config.data}
            nodes={(nodes.data ?? []).map(({ id, name }) => ({ value: id, label: name }))}
            squads={(squads.data ?? []).map(({ id, name }) => ({ value: id, label: name }))}
            users={(users.data ?? []).map(({ id, username }) => ({ value: id, label: username }))}
            onSaved={config.setData}
          />
        )}
      </Card>
    </Flex>
  );
}
