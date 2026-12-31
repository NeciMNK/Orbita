// Certificates page: TLS certificates of the panel, and the proxy through which the panel
// itself reaches the certificate authority, Cloudflare and Telegram.
//
// Data flow: issuing runs in the background on the server, so the list is polled to follow the
// status. Secrets are only sent, never loaded: the API returns neither private keys nor API
// tokens, and masks the password of the proxy. The API enforces the permissions, the page
// merely disables the controls.
import { DeleteOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Form, Input, Modal, Popconfirm, Select, Switch, Table, Tag, Tooltip, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import {
  createCertificate,
  deleteCertificate,
  errorMessage,
  getProxyConfig,
  listCertificates,
  renewCertificate,
  updateProxyConfig,
} from '../api/client';
import type { Certificate, CertificateStatus, CreateCertificateRequest, ProxyConfig } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { isFQDN, textRule } from '../validation';

const POLL_MS = 5000;
const DAY_MS = 24 * 60 * 60 * 1000;
/** The server renews automatically below this number of days. */
const RENEW_DAYS = 30;

// Limits enforced by the API.
const MAX_DOMAINS = 20;
const MAX_NO_PROXY = 100;

const STATUS_COLORS: Record<CertificateStatus, string> = {
  pending: 'processing',
  active: 'success',
  renewing: 'processing',
  error: 'error',
};

function isBusy(certificate: Certificate): boolean {
  return certificate.status === 'pending' || certificate.status === 'renewing';
}

function splitDomains(text: string): string[] {
  return text.split(/[\s,]+/).filter((domain) => domain !== '');
}

function areDomains(text: string): boolean {
  const domains = splitDomains(text);
  return (
    domains.length > 0 &&
    domains.length <= MAX_DOMAINS &&
    domains.every((domain) => isFQDN(domain.replace(/^\*\./, '')))
  );
}

/** Expiry date with the remaining days, colored once the automatic renewal is overdue. */
function Expiry({ notAfter }: { notAfter: string | null }) {
  if (!notAfter) return <>—</>;
  const expiresAt = new Date(notAfter);
  const days = Math.floor((expiresAt.getTime() - Date.now()) / DAY_MS);
  const type = days < 0 ? 'danger' : days < RENEW_DAYS ? 'warning' : 'secondary';
  return (
    <>
      {expiresAt.toLocaleDateString()}{' '}
      <Typography.Text type={type}>{days < 0 ? '(expired)' : `(${days} days left)`}</Typography.Text>
    </>
  );
}

interface IssueFormValues extends Omit<CreateCertificateRequest, 'domains'> {
  domains: string;
}

interface IssueModalProps {
  onClose: () => void;
  onIssued: () => void;
}

function IssueModal({ onClose, onIssued }: IssueModalProps) {
  const { message } = App.useApp();
  const [form] = Form.useForm<IssueFormValues>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: IssueFormValues) => {
    setSaving(true);
    try {
      await createCertificate({ ...values, domains: splitDomains(values.domains) });
      message.success('The certificate is being issued');
      onIssued();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title="Issue certificate"
      okText="Issue"
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      // A stray click must not discard a typed token.
      maskClosable={false}
    >
      <Form<IssueFormValues>
        form={form}
        layout="vertical"
        initialValues={{ staging: false, auto_renew: true }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item
          name="domains"
          label="Domains"
          extra="Separated by commas or line breaks. *.example.com covers all direct subdomains, but not example.com itself."
          rules={[
            { required: true, message: 'A domain is required' },
            textRule(areDomains, `Enter 1 to ${MAX_DOMAINS} domains such as example.com or *.example.com`),
          ]}
        >
          <Input.TextArea autoFocus rows={3} placeholder={'example.com\n*.example.com'} />
        </Form.Item>
        <Form.Item
          name="dns_zone_id"
          label="Cloudflare zone ID"
          extra="Shown on the overview page of the domain. All domains must belong to this zone."
          rules={[
            { required: true, message: 'Zone ID is required' },
            { pattern: /^[0-9a-f]{32}$/, message: 'Enter 32 lower-case hexadecimal digits' },
          ]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="cloudflare_api_token"
          label="Cloudflare API token"
          extra="Needs permission to edit DNS records of the zone. It is stored on the server for renewals. Leave empty to use ORBITA_CF_API_TOKEN."
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Form.Item
          name="email"
          label="Contact email"
          extra="Optional, sent to the certificate authority"
          rules={[{ type: 'email', message: 'Enter an email address' }]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="staging"
          label="Staging"
          valuePropName="checked"
          extra="Issues a test certificate that browsers do not trust. Use it to try out the settings without using up rate limits."
        >
          <Switch />
        </Form.Item>
        <Form.Item name="auto_renew" label="Renew automatically" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function ProxyForm({ config, onSaved }: { config: ProxyConfig; onSaved: (config: ProxyConfig) => void }) {
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [form] = Form.useForm<ProxyConfig>();
  const [saving, setSaving] = useState(false);
  const enabled = Form.useWatch('enabled', form) ?? config.enabled;

  const submit = async (values: ProxyConfig) => {
    setSaving(true);
    try {
      const saved = await updateProxyConfig(values);
      // Shows the normalized values and replaces a typed password by its mask.
      form.setFieldsValue(saved);
      onSaved(saved);
      message.success('Outbound proxy saved');
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form<ProxyConfig>
      form={form}
      layout="vertical"
      disabled={!owner || saving}
      initialValues={config}
      onFinish={(values) => void submit(values)}
    >
      <Form.Item name="enabled" label="Use a proxy" valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item
        name="url"
        label="Proxy URL"
        extra="http, https, socks5 or socks5h. A saved password is shown as ***; type it again if you change the URL."
        rules={[
          { required: enabled, message: 'Proxy URL is required' },
          textRule((text) => /^(https?|socks5h?):\/\/\S+$/i.test(text), 'Enter a URL such as socks5h://127.0.0.1:1080'),
        ]}
      >
        <Input autoComplete="off" placeholder="socks5h://user:password@127.0.0.1:1080" />
      </Form.Item>
      <Form.Item
        name="no_proxy"
        label="Reached directly"
        extra="Host names including their subdomains, IP addresses and CIDRs. Loopback and private networks never use the proxy."
      >
        <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_NO_PROXY} />
      </Form.Item>
      <Button type="primary" htmlType="submit" loading={saving}>
        Save
      </Button>
    </Form>
  );
}

export function CertificatesPage() {
  const { message } = App.useApp();
  const session = useSession();
  const writable = canWrite(session);
  const owner = isOwner(session);
  const certificates = useApi(listCertificates, POLL_MS);
  // Not polled: an update would overwrite what the owner is typing.
  const proxy = useApi(getProxyConfig);
  const [issuing, setIssuing] = useState(false);

  const run = async (action: () => Promise<unknown>, success: string) => {
    try {
      await action();
      message.success(success);
    } catch (error) {
      message.error(errorMessage(error));
    }
    // Also after a failure, which usually means that the state on screen is outdated.
    certificates.reload();
  };

  const columns: TableProps<Certificate>['columns'] = [
    {
      title: 'Domains',
      dataIndex: 'domains',
      render: (domains: string[], { cert_path }) => (
        // The path is what admins need for the configuration of their web server.
        <Tooltip title={cert_path}>
          <Flex wrap gap={4}>
            {domains.map((domain) => (
              <Tag key={domain}>{domain}</Tag>
            ))}
          </Flex>
        </Tooltip>
      ),
    },
    {
      title: 'Environment',
      dataIndex: 'staging',
      render: (staging: boolean) => <Tag color={staging ? 'orange' : 'blue'}>{staging ? 'Staging' : 'Production'}</Tag>,
    },
    {
      title: 'Status',
      dataIndex: 'status',
      render: (status: CertificateStatus, { last_error }) => (
        <Flex vertical gap={4} style={{ maxWidth: 360 }}>
          <span>
            <Tag color={STATUS_COLORS[status]}>{status}</Tag>
          </span>
          {last_error && (
            <Typography.Text type="danger" style={{ whiteSpace: 'normal' }}>
              {last_error}
            </Typography.Text>
          )}
        </Flex>
      ),
    },
    {
      title: 'Expires at',
      dataIndex: 'not_after',
      render: (notAfter: string | null) => <Expiry notAfter={notAfter} />,
    },
    {
      title: 'Auto-renew',
      dataIndex: 'auto_renew',
      render: (autoRenew: boolean) => <Tag color={autoRenew ? 'success' : 'default'}>{autoRenew ? 'On' : 'Off'}</Tag>,
    },
    {
      title: '',
      key: 'actions',
      render: (_, certificate) => {
        const busy = isBusy(certificate);
        const name = certificate.domains[0];
        return (
          <Flex gap="small">
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={busy}
              disabled={!writable || busy}
              onClick={() => void run(() => renewCertificate(certificate.id), 'The certificate is being renewed')}
            >
              Renew now
            </Button>
            <Popconfirm
              title={`Delete the certificate for ${name}?`}
              description="Its files including the private key are deleted. Programs that use them will fail."
              okText="Delete"
              okButtonProps={{ danger: true }}
              disabled={!owner || busy}
              onConfirm={() => run(() => deleteCertificate(certificate.id), 'Certificate deleted')}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={!owner || busy}
                aria-label={`Delete the certificate for ${name}`}
              />
            </Popconfirm>
          </Flex>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what="certificates" error={certificates.error} onRetry={certificates.reload} />
      <LoadError what="the outbound proxy" error={proxy.error} onRetry={proxy.reload} />
      <Card
        title="TLS certificates"
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setIssuing(true)}>
            Issue certificate
          </Button>
        }
      >
        <Table<Certificate>
          rowKey="id"
          columns={columns}
          dataSource={certificates.data ?? []}
          // Not for every poll, which would make the table flicker.
          loading={certificates.loading && !certificates.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      <Card title="Panel outbound proxy" loading={!proxy.data && proxy.loading}>
        <Typography.Paragraph type="secondary">
          Carries the panel's own requests to Let's Encrypt, Cloudflare and Telegram. Traffic of VPN users is not
          affected.
        </Typography.Paragraph>
        {proxy.data && <ProxyForm config={proxy.data} onSaved={proxy.setData} />}
      </Card>
      {issuing && (
        <IssueModal
          onClose={() => setIssuing(false)}
          onIssued={() => {
            setIssuing(false);
            certificates.reload();
          }}
        />
      )}
    </Flex>
  );
}
