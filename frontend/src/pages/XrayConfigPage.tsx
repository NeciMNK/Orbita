// Xray config page: what runs on a node, and the Nginx files in front of it.
//
// Boundary: the API deliberately offers no rendered Xray config, because that contains private
// keys and the credentials of all users. The page therefore shows an outline built from the hosts
// and says so, next to the config versions that the node reports.
import { Alert, Card, Descriptions, Empty, Flex, Select } from 'antd';
import { useState } from 'react';
import { listHosts, listNodes, listProtocols } from '../api/client';
import type { Host, InboundInfo } from '../api/client';
import { CodeBlock } from '../components/CodeBlock';
import { EdgeProxyPreviewPanel } from '../components/EdgeProxyPreviewPanel';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';

const POLL_MS = 10_000;

/** The distinct inbounds of the enabled hosts of a node that run inside of Xray. */
function xrayInbounds(hosts: Host[], nodeId: string, xrayProtocols: Set<string>): Omit<InboundInfo, 'node_id'>[] {
  // By tag: a relay and a direct host may lead to the same inbound.
  const byTag = new Map<string, Omit<InboundInfo, 'node_id'>>();
  for (const { enabled, inbound } of hosts) {
    const { node_id, ...rest } = inbound;
    if (enabled && node_id === nodeId && xrayProtocols.has(rest.protocol)) byTag.set(rest.tag, rest);
  }
  return [...byTag.values()];
}

export function XrayConfigPage() {
  const { t } = useI18n();
  const nodes = useApi(listNodes, POLL_MS);
  const hosts = useApi(listHosts, POLL_MS);
  const protocols = useApi(listProtocols);
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  const node = nodes.data?.find(({ id }) => id === chosen) ?? nodes.data?.[0];
  const xrayProtocols = new Set(
    protocols.data?.filter((driver) => driver.runtime_kind === 'xray_native').map((driver) => driver.id),
  );

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <LoadError what={t('hosts')} error={hosts.error} onRetry={hosts.reload} />
      <LoadError what={t('protocol drivers')} error={protocols.error} onRetry={protocols.reload} />
      <Card
        title={t('Xray Config')}
        loading={nodes.loading && !nodes.data}
        extra={
          <Select
            aria-label={t('Choose a node')}
            placeholder={t('Choose a node')}
            value={node?.id}
            onChange={setChosen}
            options={nodes.data?.map(({ id, name }) => ({ value: id, label: name }))}
            style={{ minWidth: 200 }}
          />
        }
      >
        {node ? (
          <Flex vertical gap="middle">
            <Alert
              type="info"
              showIcon
              title={t('This is an outline, not the full config')}
              description={t('The API does not return the rendered config of a node, because it contains private keys and the credentials of users. The outline is built from the enabled hosts.')}
            />
            {node.config_error && (
              <Alert type="error" showIcon title={t('The node refused the config')} description={node.config_error} />
            )}
            <Descriptions
              size="small"
              items={[
                { key: 'applied', label: t('Applied version'), children: node.applied_config_version },
                { key: 'desired', label: t('Desired version'), children: node.desired_config_version },
              ]}
            />
            {/* Only with complete data: an outline without inbounds would be mistaken for the truth. */}
            {hosts.data && protocols.data && (
              <CodeBlock
                title={t('Inbounds of the node')}
                text={JSON.stringify({ inbounds: xrayInbounds(hosts.data, node.id, xrayProtocols) }, null, 2)}
              />
            )}
          </Flex>
        ) : (
          <Empty description={t('No nodes yet. Add the first one on the Nodes page.')} />
        )}
      </Card>
      <Card title={t('Edge Proxy (Ports 443 / 80)')}>
        <EdgeProxyPreviewPanel />
      </Card>
    </Flex>
  );
}
