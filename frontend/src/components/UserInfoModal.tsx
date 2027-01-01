// Read-only dialog about one user: state, credentials, subscription links and connections.
//
// Data flow: the page passes everything it has loaded. The connections are derived here by the rules
// of internal/api/access_policy.go: bound hosts of the user and the squads, then the access policies.
//
// Boundary: the API never returns the key material of an inbound, so there are no links to single
// connections. Those are only in the subscription.
import { CopyOutlined, DownloadOutlined, QrcodeOutlined } from '@ant-design/icons';
import { Alert, App, Button, Descriptions, Flex, Modal, QRCode, Space, Tag, Typography } from 'antd';
import { useState } from 'react';
import type { AccessPolicy, ClusterNode, Host, Squad, SubSettings, User } from '../api/client';
import { formatBytes } from '../format';
import { useI18n } from '../i18n';
import { USER_STATUS_COLORS } from './userStatus';

/** Formats with a link of their own; the value is that of the "format" parameter. */
const FORMATS = [
  { label: 'SUB', format: 'uri', setting: 'enable_uri' },
  { label: 'JSON', format: 'xray', setting: 'enable_json' },
  { label: 'CLASH', format: 'clash', setting: 'enable_clash' },
] as const;

function admits(policy: AccessPolicy | undefined, user: User): boolean {
  return (
    policy?.mode !== 'allowlist' ||
    policy.allowed_user_ids.includes(user.id) ||
    user.squad_ids.some((id) => policy.allowed_squad_ids.includes(id))
  );
}

/** Returns the hosts that the subscription of a user contains, each once. */
function usableHosts(user: User, squads: Squad[], hosts: Host[], nodes: ClusterNode[]): Host[] {
  const bound = new Set([
    ...user.bound_host_ids,
    ...squads.filter((squad) => user.squad_ids.includes(squad.id)).flatMap((squad) => squad.bound_host_ids),
  ]);
  return hosts.filter((host) => {
    const behind = nodes.filter((node) => node.id === host.inbound.node_id || node.id === host.relay_node_id);
    return (
      host.enabled &&
      (bound.size === 0 || bound.has(host.id)) &&
      admits(host.access_policy, user) &&
      behind.every((node) => admits(node.access_policy, user))
    );
  });
}

interface UserInfoModalProps {
  user: User;
  /** Subscription link without a format, or empty if the panel does not know the public URL. */
  link: string;
  /** The lists are undefined until loaded. */
  settings: SubSettings | undefined;
  squads: Squad[] | undefined;
  hosts: Host[] | undefined;
  nodes: ClusterNode[] | undefined;
  onClose: () => void;
}

/** Shows the details of a user. */
export function UserInfoModal({ user, link, settings, squads, hosts, nodes, onClose }: UserInfoModalProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const [qrFormat, setQRFormat] = useState<string | null>(null);

  const formatLink = (format: string) => `${link}?format=${format}`;
  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      message.success(t('Copied'));
    } catch {
      message.error(t('The browser did not allow copying'));
    }
  };

  // Only if everything is loaded: a missing policy would show too many connections.
  const connections = squads && hosts && nodes ? usableHosts(user, squads, hosts, nodes) : undefined;
  const formats = FORMATS.filter(({ setting }) => settings?.[setting]);

  return (
    <Modal open width={720} title={t('User details')} footer={null} onCancel={onClose}>
      <Flex vertical gap="middle">
        <Descriptions
          size="small"
          column={1}
          bordered
          items={[
            {
              key: 'status',
              label: t('Status'),
              children: (
                <>
                  <Tag color={USER_STATUS_COLORS[user.status]}>{t(user.status)}</Tag>
                  {user.effective_is_trusted && <Tag color="green">{t('Trusted')}</Tag>}
                </>
              ),
            },
            { key: 'username', label: t('Username'), children: user.username },
            {
              key: 'token',
              label: t('Subscription ID'),
              children: (
                <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
                  {user.sub_token}
                </Typography.Text>
              ),
            },
            {
              key: 'uuid',
              label: 'UUID',
              children: (
                <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>
                  {user.vless_uuid}
                </Typography.Text>
              ),
            },
            {
              key: 'traffic',
              label: t('Traffic'),
              children: `${formatBytes(user.traffic_used_bytes)} / ${user.traffic_limit_bytes > 0 ? formatBytes(user.traffic_limit_bytes) : t('unlimited')}`,
            },
            {
              key: 'expires',
              label: t('Expires'),
              children: user.expire_at ? new Date(user.expire_at).toLocaleString(locale) : t('Never'),
            },
            {
              key: 'squads',
              label: t('Squads'),
              children: user.squad_ids.length
                ? user.squad_ids.map((id) => <Tag key={id}>{squads?.find((squad) => squad.id === id)?.name ?? id}</Tag>)
                : '—',
            },
            {
              key: 'comment',
              label: t('Comment'),
              children: <span style={{ whiteSpace: 'pre-wrap' }}>{user.comment || '—'}</span>,
            },
          ]}
        />

        <Typography.Title level={5} style={{ margin: 0 }}>
          {t('Subscription details')}
        </Typography.Title>
        {settings && !link && (
          <Alert
            type="warning"
            showIcon
            title={t('Set ORBITA_SUB_PUBLIC_URL or the subscription domain of the Edge Proxy first')}
          />
        )}
        {link &&
          formats.map(({ label, format }) => (
            <Flex key={format} vertical gap="small">
              <Flex align="center" gap="small">
                <Tag color="blue" style={{ minWidth: 56, textAlign: 'center' }}>
                  {label}
                </Tag>
                <Typography.Text ellipsis style={{ flex: 1 }}>
                  {formatLink(format)}
                </Typography.Text>
                <Space.Compact size="small">
                  <Button
                    icon={<CopyOutlined />}
                    aria-label={`${t('Copy')}: ${label}`}
                    onClick={() => void copy(formatLink(format))}
                  />
                  {/* The subscription server is another origin, so this only asks the browser to
                      download. The link is a credential and must not become a referrer. */}
                  <Button
                    icon={<DownloadOutlined />}
                    aria-label={`${t('Download file')}: ${label}`}
                    href={formatLink(format)}
                    download
                    target="_blank"
                    rel="noopener noreferrer"
                  />
                  <Button
                    icon={<QrcodeOutlined />}
                    aria-label={`${t('QR code')}: ${label}`}
                    aria-expanded={qrFormat === format}
                    onClick={() => setQRFormat(qrFormat === format ? null : format)}
                  />
                </Space.Compact>
              </Flex>
              {qrFormat === format && (
                <Flex justify="center">
                  {/* Dark on white whatever the theme is: many scanners cannot read inverted codes. */}
                  <QRCode value={formatLink(format)} size={240} color="#000" bgColor="#fff" />
                </Flex>
              )}
            </Flex>
          ))}

        <Typography.Title level={5} style={{ margin: 0 }}>
          {t('Connections in the subscription')}
          {connections && ` (${connections.length})`}
        </Typography.Title>
        {connections?.length === 0 && <Alert type="warning" showIcon title={t('No connection is available to this user')} />}
        {connections?.map((host) => (
          <Flex key={host.id} align="center" gap="small" wrap>
            <span>{host.name}</span>
            <Tag color="blue">{host.inbound.protocol}</Tag>
            {host.inbound.network && <Tag>{host.inbound.network}</Tag>}
            {host.inbound.security && <Tag color="green">{host.inbound.security}</Tag>}
          </Flex>
        ))}
        {!connections && '…'}
      </Flex>
    </Modal>
  );
}
