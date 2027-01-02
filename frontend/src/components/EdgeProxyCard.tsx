// Settings of the Edge Proxy: the Nginx that serves ports 443 and 80 of the nodes.
//
// Data flow: the status is polled to follow the nodes, while the form keeps what the owner types
// and takes values from the server only after saving. A PUT replaces all settings, so every field
// of the API has to be part of the form. Only owners may save; the API enforces that.
import { EyeOutlined } from '@ant-design/icons';
import {
  App,
  Button,
  Card,
  Col,
  Divider,
  Form,
  Input,
  Modal,
  Row,
  Select,
  Switch,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, getEdgeProxy, updateEdgeProxy } from '../api/client';
import type { EdgeProxyNode, EdgeProxySettings, EdgeProxyStatus } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { isFQDN, textRule } from '../validation';
import { EdgeProxyPreviewPanel } from './EdgeProxyPreviewPanel';
import { LoadError } from './LoadError';

const POLL_MS = 10_000;
const MAX_PORT80_PATHS = 100; // enforced by the API
const PATH_PATTERN = /^\/[A-Za-z0-9._~/-]{1,255}$/;

type Override = 'default' | 'on' | 'off';

interface EdgeForm extends Omit<EdgeProxySettings, 'node_overrides'> {
  /** By node ID. A missing entry means the default. */
  overrides?: Record<string, Override | undefined>;
}

function toForm({ node_overrides, nodes: _nodes, ...settings }: EdgeProxyStatus): EdgeForm {
  return {
    ...settings,
    overrides: Object.fromEntries(Object.entries(node_overrides).map(([id, on]) => [id, on ? 'on' : 'off'])),
  };
}

function NodeState({ node }: { node: EdgeProxyNode }) {
  const { t } = useI18n();
  if (node.active) return <Tag color="success">{t('Nginx active')}</Tag>;
  if (node.nginx_ready) return <Tag color="processing">{t('Nginx ready, not active')}</Tag>;
  return <Tag>{t('Agent does not manage Nginx')}</Tag>;
}

interface EdgeProxyFormProps {
  status: EdgeProxyStatus;
  onSaved: (status: EdgeProxyStatus) => void;
}

function EdgeProxyForm({ status, onSaved }: EdgeProxyFormProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [form] = Form.useForm<EdgeForm>();
  const [saving, setSaving] = useState(false);
  const domainRule = textRule(isFQDN, t('Enter a full domain name'));
  const trim = (value: string) => value.trim();

  const submit = async ({ overrides, ...values }: EdgeForm) => {
    setSaving(true);
    try {
      const saved = await updateEdgeProxy({
        ...values,
        // Cleared selects report undefined, which the API would not understand as "none".
        panel_node_id: values.panel_node_id ?? '',
        // Built from the current nodes, because the API refuses overrides of deleted ones.
        node_overrides: Object.fromEntries(
          status.nodes
            .map(({ node_id }) => [node_id, overrides?.[node_id] ?? 'default'] as const)
            .filter(([, override]) => override !== 'default')
            .map(([id, override]) => [id, override === 'on']),
        ),
      });
      // Shows the normalized values.
      form.setFieldsValue(toForm(saved));
      onSaved(saved);
      message.success(t('Edge Proxy settings saved'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  const columns: TableProps<EdgeProxyNode>['columns'] = [
    { title: t('Node'), dataIndex: 'name' },
    {
      title: t('Override'),
      key: 'override',
      render: (_, { node_id, name }) => (
        <Form.Item
          name={['overrides', node_id]}
          noStyle
          getValueProps={(value: Override | undefined) => ({ value: value ?? 'default' })}
        >
          <Select
            aria-label={`${t('Override')}: ${name}`}
            style={{ width: 180 }}
            options={[
              { value: 'default', label: t('As the default') },
              { value: 'on', label: t('Always on') },
              { value: 'off', label: t('Always off') },
            ]}
          />
        </Form.Item>
      ),
    },
    { title: t('Status'), key: 'status', render: (_, node) => <NodeState node={node} /> },
    {
      title: t('Problems'),
      dataIndex: 'problems',
      render: (problems: EdgeProxyNode['problems']) =>
        problems.length === 0
          ? '—'
          : problems.map((problem, index) => (
              <Typography.Text key={index} type="danger" style={{ display: 'block' }}>
                {problem.name}: {problem.message}
              </Typography.Text>
            )),
    },
  ];

  return (
    <Form<EdgeForm>
      form={form}
      layout="vertical"
      disabled={!owner || saving}
      initialValues={toForm(status)}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item
        name="enabled"
        label={t('Enable on all nodes')}
        valuePropName="checked"
        extra={t('Including nodes that join later. Only nodes whose agent runs with ORBITA_NGINX_ENABLED=true use Nginx.')}
      >
        <Switch />
      </Form.Item>
      <Row gutter={16}>
        <Col xs={24} lg={8}>
          <Form.Item
            name="panel_domain"
            label={t('Panel domain')}
            extra={t('Empty means the host of ORBITA_PUBLIC_URL')}
            rules={[domainRule]}
            normalize={trim}
          >
            <Input autoComplete="off" placeholder="panel.example.com" />
          </Form.Item>
        </Col>
        <Col xs={24} lg={8}>
          <Form.Item
            name="sub_domain"
            label={t('Subscription domain')}
            extra={t('Empty means the host of ORBITA_SUB_PUBLIC_URL')}
            dependencies={['panel_domain']}
            rules={[
              domainRule,
              ({ getFieldValue }) =>
                textRule(
                  (text) => text.toLowerCase() !== String(getFieldValue('panel_domain') ?? '').toLowerCase(),
                  t('Must differ from the panel domain'),
                ) as { validator: () => Promise<void> },
            ]}
            normalize={trim}
          >
            <Input autoComplete="off" placeholder="sub.example.com" />
          </Form.Item>
        </Col>
        <Col xs={24} lg={8}>
          <Form.Item
            name="panel_node_id"
            label={t('Node on the machine of the panel')}
            extra={t('Its Nginx then serves both domains. Leave empty if no node runs there.')}
            // The API uses an empty string for "none", which the select would show as an entry.
            getValueProps={(value: string | undefined) => ({ value: value || undefined })}
          >
            <Select
              allowClear
              placeholder={t('None')}
              options={status.nodes.map((node) => ({ value: node.node_id, label: node.name }))}
            />
          </Form.Item>
        </Col>
      </Row>

      <Divider titlePlacement="start">{t('Decoy site')}</Divider>
      <Form.Item
        name="decoy_domain"
        label={t('Decoy domain')}
        extra={t('Name of the site that visitors with an unknown server name see')}
        rules={[domainRule]}
        normalize={trim}
      >
        <Input autoComplete="off" placeholder="www.example.com" />
      </Form.Item>
      <Form.Item
        name="decoy_html"
        label={t('Decoy page (HTML)')}
        extra={t('At most about 3500 bytes. Empty shows a neutral page.')}
      >
        <Input.TextArea autoSize={{ minRows: 2, maxRows: 10 }} spellCheck={false} />
      </Form.Item>

      <Divider titlePlacement="start">Nginx</Divider>
      <Row gutter={16}>
        {(['cert_file', 'key_file'] as const).map((name) => (
          <Col key={name} xs={24} lg={12}>
            <Form.Item
              name={name}
              label={name === 'cert_file' ? t('Certificate file') : t('Key file')}
              extra={t('On each server, for names without a certificate of their own')}
              normalize={trim}
            >
              <Input autoComplete="off" />
            </Form.Item>
          </Col>
        ))}
      </Row>
      <Form.Item
        name="enable_ipv6"
        label={t('Listen on IPv6')}
        valuePropName="checked"
        extra={t('Opens ports 443 and 80 on IPv6 as well. Every server with Nginx must support IPv6, or Nginx rejects the configuration.')}
      >
        <Switch />
      </Form.Item>
      <Form.Item
        name="port80_paths"
        label={t('Paths on port 80')}
        extra={t('WebSocket and XHTTP paths that clients reach without TLS')}
        rules={[
          {
            validator: async (_rule: unknown, paths: string[] | undefined) => {
              if (paths?.some((path) => !PATH_PATTERN.test(path))) {
                throw new Error(t('Use paths such as /abc with letters, digits and . _ ~ / -'));
              }
            },
          },
        ]}
      >
        <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_PORT80_PATHS} />
      </Form.Item>

      <Divider titlePlacement="start">{t('Nodes and overrides')}</Divider>
      <Table<EdgeProxyNode>
        size="small"
        rowKey="node_id"
        columns={columns}
        dataSource={status.nodes}
        // All rows must stay mounted: the form submits only mounted fields.
        pagination={false}
        scroll={{ x: 'max-content' }}
        style={{ marginBottom: 24 }}
      />
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

/** Card with the settings, the state on each node and a preview of the Nginx files. */
export function EdgeProxyCard() {
  const { t } = useI18n();
  const edge = useApi(getEdgeProxy, POLL_MS);
  const [previewing, setPreviewing] = useState(false);
  return (
    <>
      <LoadError what={t('the Edge Proxy settings')} error={edge.error} onRetry={edge.reload} />
      <Card
        title={t('Edge Proxy (Ports 443 / 80)')}
        loading={!edge.data && edge.loading}
        extra={
          <Button icon={<EyeOutlined />} onClick={() => setPreviewing(true)}>
            {t('Preview Nginx Config')}
          </Button>
        }
      >
        <Typography.Paragraph type="secondary">
          {t('Nginx takes all connections on ports 443 and 80 and passes them to the inbounds, the panel and the subscription server.')}
        </Typography.Paragraph>
        {edge.data && <EdgeProxyForm status={edge.data} onSaved={edge.setData} />}
      </Card>
      {previewing && (
        <Modal open title={t('Preview Nginx Config')} footer={null} width={960} onCancel={() => setPreviewing(false)}>
          <Typography.Paragraph type="secondary">
            {t('Save your changes first to see them here.')}
          </Typography.Paragraph>
          <EdgeProxyPreviewPanel />
        </Modal>
      )}
    </>
  );
}
