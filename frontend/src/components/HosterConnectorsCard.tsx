// Connections to the APIs of hosting providers on the billing page: balances, the state of the last
// sync, and the field mapping for providers with an API of their own.
//
// Data flow: the card loads the connectors itself. A sync can book expenses and move the next payment
// of a server, so onSynced lets the page reload both. Credentials only go to the API: a stored token is
// shown as "stored", and the values of extra headers come back as "***", which keeps them when saved.
import { EditOutlined, MinusCircleOutlined, PlusOutlined, SyncOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Col, Flex, Form, Input, InputNumber, Modal, Row, Select, Switch, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createHoster,
  deleteHoster,
  errorMessage,
  listHosterDrivers,
  listHosters,
  listServerCosts,
  syncHoster,
  updateHoster,
} from '../api/client';
import type { HosterConfig, HosterConnector, HosterConnectorRequest, HosterDriver, HosterDriverID } from '../api/client';
import { formatMoney } from '../format';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { currencyCodeRule, isHttpsLink, nameRules, textRule, upperCase } from '../validation';
import { DeleteButton } from './DeleteButton';
import { LoadError } from './LoadError';

const MAX_INTERVAL_HOURS = 720; // limits of the API
const MAX_HEADERS = 20;

const DRIVER_COLORS: Record<HosterDriverID, string> = {
  hetzner: 'red',
  digitalocean: 'blue',
  vultr: 'geekblue',
  custom_http: 'purple',
};

interface HeaderRow {
  name: string;
  value: string;
}

interface HosterForm extends Omit<HosterConnectorRequest, 'config' | 'linked_server_id'> {
  linked_server_id?: string;
  config: Omit<Partial<HosterConfig>, 'extra_headers'> & { extra_headers?: HeaderRow[] };
}

const NEW_CONNECTOR: HosterForm = {
  name: '',
  driver: 'hetzner',
  enabled: true,
  sync_interval_hours: 24,
  config: { http_method: 'GET', auth_type: 'bearer', auth_header_name: 'X-API-Key', auth_query_param: 'api_key', amount_unit: 'major' },
};

function toForm(connector: HosterConnector): HosterForm {
  const { name, driver, enabled, linked_server_id, sync_interval_hours, config } = connector;
  // The fields of custom_http are empty for the other drivers; the defaults help when switching.
  const filled = driver === 'custom_http' ? config : { ...NEW_CONNECTOR.config, default_currency: config.default_currency };
  return {
    name,
    driver,
    enabled,
    linked_server_id: linked_server_id || undefined,
    sync_interval_hours,
    config: { ...filled, extra_headers: Object.entries(config.extra_headers).map(([header, value]) => ({ name: header, value })) },
  };
}

/** The fields of custom_http: where to ask, how to log in and where the values are in the answer. */
function CustomFields() {
  const { t } = useI18n();
  const form = Form.useFormInstance<HosterForm>();
  const authType = Form.useWatch(['config', 'auth_type'], form);
  const pathRule = textRule((text) => /^[^.\s]+(\.[^.\s]+)*$/.test(text), t('Paths to the values in the JSON answer, separated by dots, such as data.balance or items.0.price.'));

  return (
    <>
      <Form.Item
        name={['config', 'endpoint_url']}
        label={t('Endpoint URL')}
        rules={[
          { required: true, message: t('Enter a public https:// URL without credentials') },
          textRule(isHttpsLink, t('Enter a public https:// URL without credentials')),
        ]}
      >
        <Input autoComplete="off" placeholder="https://billing.example.com/api/v1/account" />
      </Form.Item>
      <Row gutter={16}>
        <Col xs={24} md={8}>
          <Form.Item name={['config', 'http_method']} label={t('HTTP method')}>
            <Select options={[{ value: 'GET', label: 'GET' }, { value: 'POST', label: 'POST' }]} />
          </Form.Item>
        </Col>
        <Col xs={24} md={8}>
          <Form.Item name={['config', 'auth_type']} label={t('Authentication')}>
            <Select
              options={[
                { value: 'bearer', label: t('Bearer token') },
                { value: 'header', label: t('Header') },
                { value: 'query', label: t('Query parameter') },
                { value: 'basic', label: t('Basic (user:password)') },
                { value: 'none', label: t('No authentication') },
              ]}
            />
          </Form.Item>
        </Col>
        <Col xs={24} md={8}>
          {/* Both stay mounted, so that their values are sent whatever is selected. */}
          <Form.Item name={['config', 'auth_header_name']} label={t('Header name')} hidden={authType !== 'header'}>
            <Input autoComplete="off" placeholder="X-API-Key" />
          </Form.Item>
          <Form.Item name={['config', 'auth_query_param']} label={t('Query parameter')} hidden={authType !== 'query'}>
            <Input autoComplete="off" placeholder="api_key" />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item label={t('Extra headers')}>
        <Form.List name={['config', 'extra_headers']}>
          {(fields, { add, remove }) => (
            <Flex vertical gap="small">
              {fields.map(({ key, name }) => (
                <Flex key={key} gap="small" align="baseline">
                  <Form.Item name={[name, 'name']} noStyle rules={[{ required: true, message: t('Required: {label}', { label: t('Header name') }) }]}>
                    <Input autoComplete="off" placeholder="X-Account" aria-label={t('Header name')} />
                  </Form.Item>
                  <Form.Item name={[name, 'value']} noStyle rules={[{ required: true, message: t('Required: {label}', { label: t('Value') }) }]}>
                    <Input autoComplete="off" aria-label={t('Value')} />
                  </Form.Item>
                  <Button type="text" icon={<MinusCircleOutlined />} aria-label={t('Remove the header')} onClick={() => remove(name)} />
                </Flex>
              ))}
              <Button type="dashed" icon={<PlusOutlined />} disabled={fields.length >= MAX_HEADERS} onClick={() => add()}>
                {t('Add header')}
              </Button>
            </Flex>
          )}
        </Form.List>
      </Form.Item>
      <Typography.Paragraph type="secondary">
        {t('Paths to the values in the JSON answer, separated by dots, such as data.balance or items.0.price.')}
      </Typography.Paragraph>
      <Row gutter={16}>
        <Col xs={24} md={12}>
          <Form.Item name={['config', 'balance_path']} label={t('Balance')} rules={[pathRule]}>
            <Input autoComplete="off" placeholder="data.balance" />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item name={['config', 'currency_path']} label={t('Currency code')} rules={[pathRule]}>
            <Input autoComplete="off" placeholder="data.currency" />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item
            name={['config', 'amount_path']}
            label={t('Cost per renewal')}
            extra={t('Needs an invoice ID or a next payment date')}
            rules={[pathRule]}
          >
            <Input autoComplete="off" placeholder="data.renewal_cost" />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item name={['config', 'amount_unit']} label={t('Amounts are in')}>
            <Select
              options={[
                { value: 'major', label: t('units (12.50)') },
                { value: 'minor', label: t('cents (1250)') },
              ]}
            />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item name={['config', 'next_due_path']} label={t('Next payment')} rules={[pathRule]}>
            <Input autoComplete="off" placeholder="data.next_due_date" />
          </Form.Item>
        </Col>
        <Col xs={24} md={12}>
          <Form.Item name={['config', 'invoice_id_path']} label={t('Invoice ID')} rules={[pathRule]}>
            <Input autoComplete="off" placeholder="data.invoice_id" />
          </Form.Item>
        </Col>
      </Row>
    </>
  );
}

interface HosterModalProps {
  /** Absent for a new connector. */
  connector?: HosterConnector;
  drivers: HosterDriver[];
  servers: { value: string; label: string }[];
  onClose: () => void;
  onSaved: () => void;
}

function HosterModal({ connector, drivers, servers, onClose, onSaved }: HosterModalProps) {
  const { t, tx } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<HosterForm>();
  const [saving, setSaving] = useState(false);
  const initial = connector ? toForm(connector) : NEW_CONNECTOR;
  const driver = Form.useWatch('driver', form) ?? initial.driver;
  const authType = Form.useWatch(['config', 'auth_type'], form);
  const custom = driver === 'custom_http';
  const stored = connector?.has_token === true && connector.driver === driver;
  const description = drivers.find(({ id }) => id === driver)?.description;

  const submit = async (values: HosterForm) => {
    const { extra_headers: headers, api_token: token, ...config } = values.config;
    const body: HosterConnectorRequest = {
      ...values,
      linked_server_id: values.linked_server_id ?? '',
      config: {
        ...config,
        extra_headers: Object.fromEntries((headers ?? []).map(({ name, value }) => [name, value])),
        ...(token ? { api_token: token } : {}),
      },
    };
    setSaving(true);
    try {
      await (connector ? updateHoster(connector.id, body) : createHoster(body));
      message.success(t('Saved {name}', { name: values.name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      width={custom ? 760 : undefined}
      title={connector ? t('Edit {name}', { name: connector.name }) : t('Add hoster API')}
      okText={connector ? t('Save') : t('Add')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<HosterForm> form={form} layout="vertical" initialValues={initial} onFinish={(values) => void submit(values)}>
        <Form.Item name="driver" label={t('Provider')} extra={description && tx(description)}>
          <Select<HosterDriverID> options={drivers.map(({ id, name }) => ({ value: id, label: name }))} />
        </Form.Item>
        <Form.Item name="name" label={t('Name')} rules={nameRules(t, t('Name'))}>
          <Input autoFocus autoComplete="off" />
        </Form.Item>
        {custom && <CustomFields />}
        {!(custom && authType === 'none') && (
          <Form.Item
            name={['config', 'api_token']}
            label={t('API token')}
            extra={stored && t('Stored. Leave empty to keep it.')}
            rules={[{ required: !stored, message: t('Required: {label}', { label: t('API token') }) }]}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        )}
        {(custom || driver === 'hetzner') && (
          <Form.Item name={['config', 'default_currency']} label={t('Default currency')} normalize={upperCase} rules={[currencyCodeRule(t)]}>
            <Input autoComplete="off" maxLength={3} placeholder="EUR" />
          </Form.Item>
        )}
        <Form.Item name="linked_server_id" label={t('Linked server')} extra={t('Its next payment follows the provider')}>
          <Select allowClear placeholder={t('None')} options={servers} showSearch={{ optionFilterProp: 'label' }} />
        </Form.Item>
        <Row gutter={16}>
          <Col xs={24} md={12}>
            <Form.Item name="enabled" label={t('Sync automatically')} valuePropName="checked">
              <Switch />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="sync_interval_hours"
              label={t('Ask every (hours)')}
              extra={t('0 means only on request')}
              rules={[{ required: true, message: t('Required: {label}', { label: t('Ask every (hours)') }) }]}
            >
              <InputNumber min={0} max={MAX_INTERVAL_HOURS} precision={0} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>
        <Alert type="info" showIcon title={t('Costs are booked from the first sync on. Do not also pay the same server by hand.')} />
      </Form>
    </Modal>
  );
}

interface HosterConnectorsCardProps {
  writable: boolean;
  /** Called after each sync, because it can book expenses and move the next payment of a server. */
  onSynced: () => void;
}

/** Shows the connected hoster APIs and lets operators change and sync them. */
export function HosterConnectorsCard({ writable, onSynced }: HosterConnectorsCardProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const hosters = useApi(listHosters);
  const drivers = useApi(listHosterDrivers);
  const costs = useApi(listServerCosts);
  const [editing, setEditing] = useState<HosterConnector | 'new'>();
  const [syncing, setSyncing] = useState<string>();

  const sync = async (connector: HosterConnector) => {
    setSyncing(connector.id);
    try {
      const report = await syncHoster(connector.id);
      if (report.connector.last_status === 'error') {
        message.error(`${connector.name}: ${report.connector.last_error}`);
      } else {
        message.success(t('Synced {name}. New expenses: {count}', { name: connector.name, count: report.recorded.length }));
      }
      onSynced();
    } catch (error) {
      message.error(errorMessage(error));
    }
    setSyncing(undefined);
    hosters.reload();
  };

  const removeHoster = async (connector: HosterConnector) => {
    try {
      await deleteHoster(connector.id);
      message.success(t('Deleted {name}', { name: connector.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    hosters.reload();
  };

  const columns: TableProps<HosterConnector>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    {
      title: t('Provider'),
      dataIndex: 'driver',
      render: (id: HosterDriverID) => <Tag color={DRIVER_COLORS[id]}>{drivers.data?.find((driver) => driver.id === id)?.name ?? id}</Tag>,
    },
    {
      title: t('Balance'),
      dataIndex: 'last_balance_cents',
      render: (cents: number | null, connector) => (cents === null ? '—' : formatMoney(cents, connector.currency)),
    },
    {
      title: t('Last sync'),
      dataIndex: 'last_sync_at',
      render: (at: string | null, connector) =>
        at ? (
          <Flex gap="small" align="center">
            <Tooltip title={connector.last_error}>
              <Tag color={connector.last_status === 'ok' ? 'success' : 'error'}>{connector.last_status === 'ok' ? 'OK' : t('Error')}</Tag>
            </Tooltip>
            {new Date(at).toLocaleString(locale)}
          </Flex>
        ) : (
          t('Never')
        ),
    },
    {
      title: t('Linked server'),
      dataIndex: 'linked_server_id',
      render: (id: string) => (id ? (costs.data?.servers.find((server) => server.id === id)?.name ?? id) : '—'),
    },
    {
      title: '',
      key: 'actions',
      render: (_, connector) => (
        <Flex gap="small">
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={syncing === connector.id}
            disabled={!writable || (syncing !== undefined && syncing !== connector.id)}
            onClick={() => void sync(connector)}
          >
            {t('Sync now')}
          </Button>
          <Button
            size="small"
            icon={<EditOutlined />}
            disabled={!writable}
            aria-label={t('Edit {name}', { name: connector.name })}
            onClick={() => setEditing(connector)}
          />
          <DeleteButton
            name={connector.name}
            description={t('Payments that are already booked stay in the ledger.')}
            disabled={!writable}
            onConfirm={() => removeHoster(connector)}
          />
        </Flex>
      ),
    },
  ];

  return (
    <Card
      id="hosters"
      title={t('Hoster APIs')}
      extra={
        <Button
          type="primary"
          icon={<PlusOutlined />}
          disabled={!writable || !drivers.data}
          onClick={() => {
            costs.reload(); // servers may have been added in the card above
            setEditing('new');
          }}
        >
          {t('Add hoster API')}
        </Button>
      }
    >
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">
          {t('Connect the API of a hosting provider to see the balance and to book renewals as expenses. Each invoice is booked only once.')}
        </Typography.Text>
        <LoadError what={t('hoster APIs')} error={hosters.error ?? drivers.error} onRetry={() => { hosters.reload(); drivers.reload(); }} />
        <LoadError what={t('server & domain expenses')} error={costs.error} onRetry={costs.reload} />
        <Table<HosterConnector>
          rowKey="id"
          columns={columns}
          dataSource={hosters.data ?? []}
          loading={hosters.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Flex>
      {editing && (
        <HosterModal
          connector={editing === 'new' ? undefined : editing}
          drivers={drivers.data ?? []}
          servers={(costs.data?.servers ?? []).map(({ id, name }) => ({ value: id, label: name }))}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            hosters.reload();
          }}
        />
      )}
    </Card>
  );
}
