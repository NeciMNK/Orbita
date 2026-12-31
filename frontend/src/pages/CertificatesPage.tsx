// Certificates page: TLS certificates of the panel, the Edge Proxy (Nginx on ports 443 and 80, see
// EdgeProxyCard), and the proxy through which the panel itself reaches the certificate authority, Cloudflare and Telegram.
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
import { EdgeProxyCard } from '../components/EdgeProxyCard';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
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
  const { t, locale } = useI18n();
  if (!notAfter) return <>—</>;
  const expiresAt = new Date(notAfter);
  const days = Math.floor((expiresAt.getTime() - Date.now()) / DAY_MS);
  const type = days < 0 ? 'danger' : days < RENEW_DAYS ? 'warning' : 'secondary';
  return (
    <>
      {expiresAt.toLocaleDateString(locale)}{' '}
      <Typography.Text type={type}>{days < 0 ? t('(expired)') : t('({days} days left)', { days })}</Typography.Text>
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
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<IssueFormValues>();
  const [saving, setSaving] = useState(false);

  const submit = async (values: IssueFormValues) => {
    setSaving(true);
    try {
      await createCertificate({ ...values, domains: splitDomains(values.domains) });
      message.success(t('The certificate is being issued'));
      onIssued();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Issue certificate')}
      okText={t('Issue')}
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
          label={t('Domains')}
          extra={t('Separated by commas or line breaks. *.example.com covers all direct subdomains, but not example.com itself.')}
          rules={[
            { required: true, message: t('A domain is required') },
            textRule(areDomains, t('Enter 1 to {max} domains such as example.com or *.example.com', { max: MAX_DOMAINS })),
          ]}
        >
          <Input.TextArea autoFocus rows={3} placeholder={'example.com\n*.example.com'} />
        </Form.Item>
        <Form.Item
          name="dns_zone_id"
          label={t('Cloudflare zone ID')}
          extra={t('Shown on the overview page of the domain. All domains must belong to this zone.')}
          rules={[
            { required: true, message: t('Zone ID is required') },
            { pattern: /^[0-9a-f]{32}$/, message: t('Enter 32 lower-case hexadecimal digits') },
          ]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="cloudflare_api_token"
          label={t('Cloudflare API token')}
          extra={t('Needs permission to edit DNS records of the zone. It is stored on the server for renewals. Leave empty to use ORBITA_CF_API_TOKEN.')}
        >
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Form.Item
          name="email"
          label={t('Contact email')}
          extra={t('Optional, sent to the certificate authority')}
          rules={[{ type: 'email', message: t('Enter an email address') }]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="staging"
          label={t('Staging')}
          valuePropName="checked"
          extra={t('Issues a test certificate that browsers do not trust. Use it to try out the settings without using up rate limits.')}
        >
          <Switch />
        </Form.Item>
        <Form.Item name="auto_renew" label={t('Renew automatically')} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
}

function ProxyForm({ config, onSaved }: { config: ProxyConfig; onSaved: (config: ProxyConfig) => void }) {
  const { t } = useI18n();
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
      message.success(t('Outbound proxy saved'));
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
      <Form.Item name="enabled" label={t('Use a proxy')} valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item
        name="url"
        label={t('Proxy URL')}
        extra={t('http, https, socks5 or socks5h. A saved password is shown as ***; type it again if you change the URL.')}
        rules={[
          { required: enabled, message: t('Proxy URL is required') },
          textRule((text) => /^(https?|socks5h?):\/\/\S+$/i.test(text), t('Enter a URL such as socks5h://127.0.0.1:1080')),
        ]}
      >
        <Input autoComplete="off" placeholder="socks5h://user:password@127.0.0.1:1080" />
      </Form.Item>
      <Form.Item
        name="no_proxy"
        label={t('Reached directly')}
        extra={t('Host names including their subdomains, IP addresses and CIDRs. Loopback and private networks never use the proxy.')}
      >
        <Select mode="tags" open={false} tokenSeparators={[',', ' ']} maxCount={MAX_NO_PROXY} />
      </Form.Item>
      <Button type="primary" htmlType="submit" loading={saving}>
        {t('Save')}
      </Button>
    </Form>
  );
}

export function CertificatesPage() {
  const { t } = useI18n();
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
      title: t('Domains'),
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
      title: t('Environment'),
      dataIndex: 'staging',
      render: (staging: boolean) => <Tag color={staging ? 'orange' : 'blue'}>{staging ? t('Staging') : t('Production')}</Tag>,
    },
    {
      title: t('Status'),
      dataIndex: 'status',
      render: (status: CertificateStatus, { last_error }) => (
        <Flex vertical gap={4} style={{ maxWidth: 360 }}>
          <span>
            <Tag color={STATUS_COLORS[status]}>{t(status)}</Tag>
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
      title: t('Expires at'),
      dataIndex: 'not_after',
      render: (notAfter: string | null) => <Expiry notAfter={notAfter} />,
    },
    {
      title: t('Auto-renew'),
      dataIndex: 'auto_renew',
      render: (autoRenew: boolean) => <Tag color={autoRenew ? 'success' : 'default'}>{autoRenew ? t('On') : t('Off')}</Tag>,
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
              onClick={() => void run(() => renewCertificate(certificate.id), t('The certificate is being renewed'))}
            >
              {t('Renew now')}
            </Button>
            <Popconfirm
              title={t('Delete the certificate for {name}?', { name })}
              description={t('Its files including the private key are deleted. Programs that use them will fail.')}
              okText={t('Delete')}
              okButtonProps={{ danger: true }}
              disabled={!owner || busy}
              onConfirm={() => run(() => deleteCertificate(certificate.id), t('Certificate deleted'))}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={!owner || busy}
                aria-label={t('Delete the certificate for {name}', { name })}
              />
            </Popconfirm>
          </Flex>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('certificates')} error={certificates.error} onRetry={certificates.reload} />
      <LoadError what={t('the outbound proxy')} error={proxy.error} onRetry={proxy.reload} />
      <Card
        title={t('TLS certificates')}
        extra={
          <Button type="primary" icon={<PlusOutlined />} disabled={!writable} onClick={() => setIssuing(true)}>
            {t('Issue certificate')}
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
      <div id="edge-proxy">
        <EdgeProxyCard />
      </div>
      <Card id="outbound-proxy" title={t('Panel outbound proxy')} loading={!proxy.data && proxy.loading}>
        <Typography.Paragraph type="secondary">
          {t('Carries the requests of the panel itself to Let’s Encrypt, Cloudflare and Telegram. Traffic of VPN users is not affected.')}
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
