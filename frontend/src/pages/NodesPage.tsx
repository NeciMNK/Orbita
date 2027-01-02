// Nodes page: the table of all nodes, their access policies, the "Add node" flow and the restore
// bundle for a lost node. Both flows create a join token; the node appears once its server has run the
// command. In two cases the node is registered first and the token is made for the existing node: with
// an automatic subdomain, because its name has to be reserved and published, and for a node_admin, who
// becomes the owner of the node by registering it.
import { LockOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Descriptions, Flex, Form, Input, Modal, Popconfirm, Progress, Select, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createJoinToken, createNode, createRestoreBundle, errorMessage, listNodes, updateNodeAccess } from '../api/client';
import type { ClusterNode, CreatedNode, CreateJoinTokenRequest, JoinToken, NodeRestoreBundle, NodeRole } from '../api/client';
import { AccessPolicyModal, AccessTag } from '../components/AccessPolicyModal';
import { AutoDNSFields } from '../components/AutoDNSFields';
import { LoadError } from '../components/LoadError';
import { NodeStatusDot, ROLE_LABELS } from '../components/NodeStatusDot';
import { formatNodeAddress, formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { canAddNodes, canWriteNodes, isOwner, isScoped, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';
import { noMarkupRule } from '../validation';

const POLL_MS = 5_000;
const MAX_NAME_LENGTH = 64; // enforced by the API

const ROLES = Object.keys(ROLE_LABELS) as NodeRole[];

const TTL_OPTIONS: { value: number; label: MessageKey }[] = [
  { value: 15, label: '15 minutes' },
  { value: 60, label: '1 hour' },
  { value: 24 * 60, label: '24 hours' },
];

interface JoinForm {
  name: string;
  address?: string;
  country_code?: string;
  role: NodeRole;
  ttl_minutes: number;
  /** Only present if the DNS settings allow automatic names. */
  auto_dns?: boolean;
  ip?: string;
  ipv6?: string;
}

interface JoinModalProps {
  /** Existing node to join again; undefined to add a new one. */
  node?: ClusterNode;
  onClose: () => void;
}

function JoinModal({ node, onClose }: JoinModalProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<JoinForm>();
  const [saving, setSaving] = useState(false);
  const [token, setToken] = useState<JoinToken | null>(null);
  // Kept if the token fails after the node was registered, so that another try does not add it again.
  const [created, setCreated] = useState<CreatedNode | null>(null);
  const autoDNS = Form.useWatch('auto_dns', form) ?? false;
  const scoped = isScoped(useSession());

  const submit = async (values: JoinForm) => {
    setSaving(true);
    try {
      let target: ClusterNode | undefined = node ?? created ?? undefined;
      const spec = {
        name: values.name,
        country_code: values.country_code?.trim().toUpperCase() ?? '',
        role: values.role,
      };
      if (!target && (values.auto_dns || scoped)) {
        const added = await createNode(
          values.auto_dns
            ? { ...spec, auto_dns: true, ip: values.ip?.trim() ?? '', ipv6: values.ipv6?.trim() ?? '' }
            : { ...spec, auto_dns: false, address: values.address?.trim() ?? '' },
        );
        setCreated(added);
        target = added;
      }
      const body: CreateJoinTokenRequest = target
        ? { node_id: target.id, ttl_minutes: values.ttl_minutes }
        : { ...spec, address: values.address?.trim() ?? '', ttl_minutes: values.ttl_minutes };
      setToken(await createJoinToken(body));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  if (token) {
    return (
      <Modal
        open
        title={t('Run this command on the server')}
        width={720}
        footer={
          <Button type="primary" onClick={onClose}>
            {t('Done')}
          </Button>
        }
        onCancel={onClose}
        // A stray click must not discard the token, which cannot be shown again.
        maskClosable={false}
      >
        <Flex vertical gap="middle">
          {created?.dns && (
            <Alert
              type={created.dns.warning ? 'warning' : 'success'}
              showIcon
              title={
                <>
                  {t('Domain of the node')}: <Typography.Text copyable>{created.dns.fqdn}</Typography.Text>
                </>
              }
              description={
                created.dns.warning || t('DNS records created: {records}', { records: created.dns.records.join(', ') })
              }
            />
          )}
          <Typography.Text>
            {t('It installs the agent and Xray on a Linux server with systemd and connects it to this cluster. The node then appears in the table.')}
          </Typography.Text>
          <Typography.Paragraph
            code
            copyable={{ text: token.install_command }}
            style={{ margin: 0, wordBreak: 'break-all' }}
          >
            {token.install_command}
          </Typography.Paragraph>
          <Alert
            type="warning"
            showIcon
            title={t('The command contains a secret token')}
            description={t('It works once, until {time}, and is not shown again.', { time: new Date(token.expires_at).toLocaleString(locale) })}
          />
        </Flex>
      </Modal>
    );
  }

  return (
    <Modal
      open
      title={node ? t('Join {name} again', { name: node.name }) : t('Add node')}
      okText={t('Generate command')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<JoinForm>
        form={form}
        layout="vertical"
        initialValues={{ role: 'direct', ttl_minutes: 60 }}
        onFinish={(values) => void submit(values)}
      >
        {node ? (
          <Typography.Paragraph type="secondary">
            {t('Use this after reinstalling the server. The previous certificate of the node stops working once the new one is in use.')}
          </Typography.Paragraph>
        ) : created ? (
          <Typography.Paragraph type="secondary">
            {created.domain
              ? t('The node {name} with the domain {domain} is registered. Only its command is still missing.', {
                  name: created.name,
                  domain: created.domain,
                })
              : t('The node {name} is registered. Only its command is still missing.', { name: created.name })}
          </Typography.Paragraph>
        ) : (
          <>
            <Form.Item
              name="name"
              label={t('Name')}
              rules={[
                { required: true, whitespace: true, message: t('Name is required') },
                { max: MAX_NAME_LENGTH, message: t('Use at most {max} characters', { max: MAX_NAME_LENGTH }) },
                noMarkupRule(t),
              ]}
              normalize={(value: string) => value.trimStart()}
            >
              <Input autoFocus autoComplete="off" placeholder="nl-1" />
            </Form.Item>
            <Form.Item name="role" label={t('Role')}>
              <Select options={ROLES.map((value) => ({ value, label: t(ROLE_LABELS[value]) }))} />
            </Form.Item>
            <Form.Item
              name="country_code"
              label={t('Country')}
              rules={[{ required: autoDNS, pattern: /^[A-Za-z]{2}$/, message: t('Enter a two-letter code') }]}
            >
              <Input autoComplete="off" maxLength={2} placeholder="NL" />
            </Form.Item>
            <AutoDNSFields />
            {!autoDNS && (
              <Form.Item name="address" label={t('Address')} extra={t('Optional host name or IP address')}>
                <Input autoComplete="off" placeholder="nl-1.example.com" />
              </Form.Item>
            )}
          </>
        )}
        <Form.Item name="ttl_minutes" label={t('Command valid for')}>
          <Select options={TTL_OPTIONS.map(({ value, label }) => ({ value, label: t(label) }))} />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function RestoreModal({ bundle, onClose }: { bundle: NodeRestoreBundle; onClose: () => void }) {
  const { t, locale } = useI18n();
  const { node, identity, config } = bundle;
  return (
    <Modal
      open
      title={t('Restore {name}', { name: node.name })}
      width={720}
      footer={
        <Button type="primary" onClick={onClose}>
          {t('Done')}
        </Button>
      }
      onCancel={onClose}
      // A stray click must not discard the token, which cannot be shown again.
      maskClosable={false}
    >
      <Flex vertical gap="middle">
        <Typography.Text>
          {t('Run this command as root on the replacement server. It takes over the ID, settings and config of the lost node.')}
        </Typography.Text>
        <Typography.Paragraph
          code
          copyable={{ text: bundle.rejoin_command }}
          style={{ margin: 0, wordBreak: 'break-all' }}
        >
          {bundle.rejoin_command}
        </Typography.Paragraph>
        <Alert
          type="warning"
          showIcon
          title={t('The command contains a secret token')}
          description={`${t('It works once, until {time}, and is not shown again.', { time: new Date(bundle.expires_at).toLocaleString(locale) })} ${t('The certificate of the old server stops working as soon as the new one has joined.')}`}
        />
        <Descriptions
          size="small"
          column={1}
          bordered
          items={[
            { key: 'id', label: t('Node ID'), children: node.id },
            { key: 'address', label: t('Address'), children: node.address || '—' },
            { key: 'masters', label: t('Masters'), children: bundle.master_endpoints.join(', ') },
            { key: 'config', label: t('Config version'), children: config.version },
            {
              key: 'certificate',
              label: t('Last certificate'),
              children: identity.cert_issued_at ? new Date(identity.cert_issued_at).toLocaleString(locale) : t('Never joined'),
            },
            {
              key: 'ca',
              label: t('Cluster CA (SHA-256)'),
              children: <span style={{ wordBreak: 'break-all' }}>{identity.ca_sha256}</span>,
            },
          ]}
        />
        {/* The address is not detected: clients would keep connecting to the lost server. */}
        <Typography.Text type="secondary">
          {t('If the new server has another IP address, update the DNS records and hosts that point to the old one.')}
        </Typography.Text>
      </Flex>
    </Modal>
  );
}

function Usage({ node, percent }: { node: ClusterNode; percent: number }) {
  // An offline node has no current values; 0% would look like an idle one.
  if (node.status === 'offline') return <>—</>;
  return (
    <Progress
      percent={percent}
      size="small"
      status="normal"
      format={(value) => formatPercent(value ?? 0)}
      style={{ width: 120, margin: 0 }}
    />
  );
}

function ConfigVersion({ node }: { node: ClusterNode }) {
  const { t } = useI18n();
  if (node.config_error) {
    return (
      <Tooltip title={node.config_error}>
        <Tag color="error">
          {t('v{applied} (v{desired} failed)', { applied: node.applied_config_version, desired: node.desired_config_version })}
        </Tag>
      </Tooltip>
    );
  }
  if (node.applied_config_version !== node.desired_config_version) {
    return (
      <Tag color="processing">
        v{node.applied_config_version} → v{node.desired_config_version}
      </Tag>
    );
  }
  return <Tag>v{node.applied_config_version}</Tag>;
}

export function NodesPage() {
  const { t, locale } = useI18n();
  const nodes = useApi(listNodes, POLL_MS);
  const { message } = App.useApp();
  const session = useSession();
  const writable = canWriteNodes(session);
  const owner = isOwner(session);
  const [joining, setJoining] = useState<{ node?: ClusterNode } | null>(null);
  const [accessNode, setAccessNode] = useState<ClusterNode | null>(null);
  const [bundle, setBundle] = useState<NodeRestoreBundle | null>(null);
  const [restoringId, setRestoringId] = useState<string | null>(null);

  const restore = async (node: ClusterNode) => {
    setRestoringId(node.id);
    try {
      setBundle(await createRestoreBundle(node.id));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setRestoringId(null);
    }
  };

  const columns: TableProps<ClusterNode>['columns'] = [
    {
      title: t('Name'),
      dataIndex: 'name',
      sorter: (a, b) => a.name.localeCompare(b.name),
      render: (name: string, node) => (
        <Flex vertical>
          {name}
          {/* An address that is the same name would only repeat it. */}
          {node.domain && node.domain !== node.address && (
            <Typography.Text copyable>{node.domain}</Typography.Text>
          )}
          {formatNodeAddress(node) && <Typography.Text type="secondary">{formatNodeAddress(node)}</Typography.Text>}
        </Flex>
      ),
    },
    {
      title: t('Status'),
      key: 'status',
      render: (_, node) => <NodeStatusDot status={node.status} enrolled={node.enrolled} />,
    },
    { title: t('Country'), dataIndex: 'country_code', render: (code: string) => code || '—' },
    { title: t('Role'), dataIndex: 'role', render: (role: NodeRole) => <Tag>{t(ROLE_LABELS[role])}</Tag> },
    {
      title: 'CPU',
      key: 'cpu',
      render: (_, node) => <Usage node={node} percent={node.cpu_percent} />,
    },
    {
      title: 'RAM',
      key: 'ram',
      render: (_, node) => <Usage node={node} percent={node.ram_percent} />,
    },
    {
      title: t('Load'),
      key: 'load_score',
      sorter: (a, b) => a.load_score - b.load_score,
      render: (_, node) => (node.status === 'offline' ? '—' : node.load_score.toFixed(2)),
    },
    {
      title: t('Users online'),
      key: 'online_users',
      render: (_, node) => (node.status === 'offline' ? '—' : node.online_users),
    },
    { title: t('Access'), key: 'access', render: (_, node) => <AccessTag policy={node.access_policy} /> },
    { title: t('Config'), key: 'config', render: (_, node) => <ConfigVersion node={node} /> },
    {
      title: t('Last seen'),
      key: 'last_seen_at',
      render: (_, node) => (node.last_seen_at ? new Date(node.last_seen_at).toLocaleString(locale) : t('Never')),
    },
    {
      title: '',
      key: 'actions',
      render: (_, node) => (
        <Space>
          <Button size="small" icon={<LockOutlined />} disabled={!writable} onClick={() => setAccessNode(node)}>
            {t('Access')}
          </Button>
          <Button size="small" disabled={!writable} onClick={() => setJoining({ node })}>
            {t('Join command')}
          </Button>
          <Popconfirm
            title={t('Create a restore bundle for {name}?', { name: node.name })}
            description={t('Use it to replace a lost server. Whoever runs its command takes the place of this node.')}
            okText={t('Create')}
            disabled={!owner || restoringId !== null}
            onConfirm={() => restore(node)}
          >
            <Button size="small" disabled={!owner || restoringId !== null} loading={restoringId === node.id}>
              {t('Restore Bundle')}
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <Card
        title={t('Nodes')}
        extra={
          <Space>
            <Button icon={<ReloadOutlined />} loading={nodes.loading} onClick={nodes.reload}>
              {t('Reload')}
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              disabled={!canAddNodes(session)}
              onClick={() => setJoining({})}
            >
              {t('Add node')}
            </Button>
          </Space>
        }
      >
        <Table<ClusterNode>
          rowKey="id"
          columns={columns}
          dataSource={nodes.data ?? []}
          loading={nodes.loading && !nodes.data}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      {accessNode && (
        <AccessPolicyModal
          name={accessNode.name}
          policy={accessNode.access_policy}
          save={(policy) => updateNodeAccess(accessNode.id, policy)}
          onClose={() => setAccessNode(null)}
          onSaved={() => {
            setAccessNode(null);
            nodes.reload();
          }}
        />
      )}
      {bundle && (
        <RestoreModal
          bundle={bundle}
          onClose={() => {
            setBundle(null);
            nodes.reload();
          }}
        />
      )}
      {joining && (
        <JoinModal
          node={joining.node}
          onClose={() => {
            setJoining(null);
            nodes.reload();
          }}
        />
      )}
    </Flex>
  );
}
