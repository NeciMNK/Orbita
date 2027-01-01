// Live state of the egress bridge, through which the panel reaches Telegram by one of its own nodes.
import { Flex, Tag, Typography } from 'antd';
import type { ProxyStatus } from '../api/client';
import { useI18n } from '../i18n';

/** Shows whether the bridge is off, searching for a node, or active, and why it does not work. */
export function BridgeStatusTag({ proxy }: { proxy: ProxyStatus }) {
  const { t, locale } = useI18n();
  const { active, node_name: node, last_check: checked, last_error: error } = proxy.bridge_status;
  if (!proxy.auto_egress_bridge) return <Tag>{t('Off')}</Tag>;
  return (
    <Flex vertical gap={4} align="start">
      {active ? (
        <Tag color="success">{t('Active through {node}', { node })}</Tag>
      ) : (
        <Tag color={error ? 'error' : 'processing'}>{error ? t('Not connected') : t('Looking for a node...')}</Tag>
      )}
      {error && <Typography.Text type="danger">{error}</Typography.Text>}
      {checked && (
        <Typography.Text type="secondary">
          {t('Last checked')}: {new Date(checked).toLocaleString(locale)}
        </Typography.Text>
      )}
    </Flex>
  );
}
