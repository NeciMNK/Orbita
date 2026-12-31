// Nodes page: the table of all nodes, the "Add node" flow and the restore bundle for a lost
// node. Both flows only create a join token; the node appears once its server has run the
// command.
import { PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Descriptions, Flex, Form, Input, Modal, Popconfirm, Progress, Select, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { createJoinToken, createRestoreBundle, errorMessage, listNodes } from '../api/client';
import type { ClusterNode, CreateJoinTokenRequest, JoinToken, NodeRestoreBundle, NodeRole } from '../api/client';
import { LoadError } from '../components/LoadError';
import { NodeStatusDot, ROLE_LABELS } from '../components/NodeStatusDot';
import { formatPercent } from '../format';
import { useApi } from '../hooks/useApi';
import { canWrite, isOwner, useSession } from '../hooks/useSession';

const POLL_MS = 5_000;
const MAX_NAME_LENGTH = 64; // enforced by the API

const ROLE_OPTIONS = (Object.keys(ROLE_LABELS) as NodeRole[]).map((value) => ({
  value,
  label: ROLE_LABELS[value],
}));

const TTL_OPTIONS = [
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
}

interface JoinModalProps {
  /** Existing node to join again; undefined to add a new one. */
  node?: ClusterNode;
  onClose: () => void;
}

function JoinModal({ node, onClose }: JoinModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<JoinForm>();
  const [saving, setSaving] = useState(false);
  const [token, setToken] = useState<JoinToken | null>(null);

  const submit = async (values: JoinForm) => {
    const body: CreateJoinTokenRequest = node
      ? { node_id: node.id, ttl_minutes: values.ttl_minutes }
      : {
          name: values.name,
          address: values.address?.trim() ?? '',
          country_code: values.country_code?.trim().toUpperCase() ?? '',
          role: values.role,
          ttl_minutes: values.ttl_minutes,
        };
    setSaving(true);
    try {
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
        title="Run this command on the server"
        width={720}
        footer={
          <Button type="primary" onClick={onClose}>
            Done
          </Button>
        }
        onCancel={onClose}
        // A stray click must not discard the token, which cannot be shown again.
        maskClosable={false}
      >
        <Flex vertical gap="middle">
          <Typography.Text>
            It installs the agent and Xray on a Linux server with systemd and connects it to this
            cluster. The node then appears in the table.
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
            title="The command contains a secret token"
            description={`It works once, until ${new Date(token.expires_at).toLocaleString()}, and is not shown again.`}
          />
        </Flex>
      </Modal>
    );
  }

  return (
    <Modal
      open
      title={node ? `Join ${node.name} again` : 'Add node'}
      okText="Generate command"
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
            Use this after reinstalling the server. The previous certificate of the node stops
            working once the new one is in use.
          </Typography.Paragraph>
        ) : (
          <>
            <Form.Item
              name="name"
              label="Name"
              rules={[
                { required: true, whitespace: true, message: 'Name is required' },
                { max: MAX_NAME_LENGTH },
              ]}
              normalize={(value: string) => value.trimStart()}
            >
              <Input autoFocus autoComplete="off" placeholder="nl-1" />
            </Form.Item>
            <Form.Item name="role" label="Role">
              <Select options={ROLE_OPTIONS} />
            </Form.Item>
            <Form.Item
              name="country_code"
              label="Country"
              rules={[{ pattern: /^[A-Za-z]{2}$/, message: 'Enter a two-letter code' }]}
            >
              <Input autoComplete="off" maxLength={2} placeholder="NL" />
            </Form.Item>
            <Form.Item name="address" label="Address" extra="Optional host name or IP address">
              <Input autoComplete="off" placeholder="nl-1.example.com" />
            </Form.Item>
          </>
        )}
        <Form.Item name="ttl_minutes" label="Command valid for">
          <Select options={TTL_OPTIONS} />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function RestoreModal({ bundle, onClose }: { bundle: NodeRestoreBundle; onClose: () => void }) {
  const { node, identity, config } = bundle;
  return (
    <Modal
      open
      title={`Restore ${node.name}`}
      width={720}
      footer={
        <Button type="primary" onClick={onClose}>
          Done
        </Button>
      }
      onCancel={onClose}
      // A stray click must not discard the token, which cannot be shown again.
      maskClosable={false}
    >
      <Flex vertical gap="middle">
        <Typography.Text>
          Run this command as root on the replacement server. It takes over the ID, settings and config of the
          lost node.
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
          title="The command contains a secret token"
          description={`It works once, until ${new Date(bundle.expires_at).toLocaleString()}, and is not shown again. The certificate of the old server stops working as soon as the new one has joined.`}
        />
        <Descriptions
          size="small"
          column={1}
          bordered
          items={[
            { key: 'id', label: 'Node ID', children: node.id },
            { key: 'address', label: 'Address', children: node.address || '—' },
            { key: 'masters', label: 'Masters', children: bundle.master_endpoints.join(', ') },
            { key: 'config', label: 'Config version', children: config.version },
            {
              key: 'certificate',
              label: 'Last certificate',
              children: identity.cert_issued_at ? new Date(identity.cert_issued_at).toLocaleString() : 'Never joined',
            },
            {
              key: 'ca',
              label: 'Cluster CA (SHA-256)',
              children: <span style={{ wordBreak: 'break-all' }}>{identity.ca_sha256}</span>,
            },
          ]}
        />
        {/* The address is not detected: clients would keep connecting to the lost server. */}
        <Typography.Text type="secondary">
          If the new server has another IP address, update the DNS records and hosts that point to the old one.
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
  if (node.config_error) {
    return (
      <Tooltip title={node.config_error}>
        <Tag color="error">
          v{node.applied_config_version} (v{node.desired_config_version} failed)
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
  const nodes = useApi(listNodes, POLL_MS);
  const { message } = App.useApp();
  const session = useSession();
  const writable = canWrite(session);
  const owner = isOwner(session);
  const [joining, setJoining] = useState<{ node?: ClusterNode } | null>(null);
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
      title: 'Name',
      dataIndex: 'name',
      sorter: (a, b) => a.name.localeCompare(b.name),
      render: (name: string, node) => (
        <Flex vertical>
          {name}
          {node.address && <Typography.Text type="secondary">{node.address}</Typography.Text>}
        </Flex>
      ),
    },
    {
      title: 'Status',
      key: 'status',
      render: (_, node) => <NodeStatusDot status={node.status} enrolled={node.enrolled} />,
    },
    { title: 'Country', dataIndex: 'country_code', render: (code: string) => code || '—' },
    { title: 'Role', dataIndex: 'role', render: (role: NodeRole) => <Tag>{ROLE_LABELS[role]}</Tag> },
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
      title: 'Load',
      key: 'load_score',
      sorter: (a, b) => a.load_score - b.load_score,
      render: (_, node) => (node.status === 'offline' ? '—' : node.load_score.toFixed(2)),
    },
    {
      title: 'Users online',
      key: 'online_users',
      render: (_, node) => (node.status === 'offline' ? '—' : node.online_users),
    },
    { title: 'Config', key: 'config', render: (_, node) => <ConfigVersion node={node} /> },
    {
      title: 'Last seen',
      key: 'last_seen_at',
      render: (_, node) => (node.last_seen_at ? new Date(node.last_seen_at).toLocaleString() : 'Never'),
    },
    {
      title: '',
      key: 'actions',
      render: (_, node) => (
        <Space>
          <Button size="small" disabled={!writable} onClick={() => setJoining({ node })}>
            Join command
          </Button>
          <Popconfirm
            title={`Create a restore bundle for ${node.name}?`}
            description="Use it to replace a lost server. Whoever runs its command takes the place of this node."
            okText="Create"
            disabled={!owner || restoringId !== null}
            onConfirm={() => restore(node)}
          >
            <Button size="small" disabled={!owner || restoringId !== null} loading={restoringId === node.id}>
              Restore Bundle
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="nodes" error={nodes.error} onRetry={nodes.reload} />
      <Card
        title="Nodes"
        extra={
          <Space>
            <Button icon={<ReloadOutlined />} loading={nodes.loading} onClick={nodes.reload}>
              Reload
            </Button>
            <Button
              type="primary"
              icon={<PlusOutlined />}
              disabled={!writable}
              onClick={() => setJoining({})}
            >
              Add node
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
