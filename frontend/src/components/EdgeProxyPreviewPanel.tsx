// Rendered Nginx files of one server. The API renders the saved settings, also while the Edge
// Proxy is off, so an owner can inspect the result before enabling it.
import { Alert, Flex, Select, Spin, Typography } from 'antd';
import { useCallback, useState } from 'react';
import { listNodes, previewEdgeProxy } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { CodeBlock } from './CodeBlock';
import { LoadError } from './LoadError';

function Preview({ nodeId }: { nodeId: string }) {
  const { t } = useI18n();
  const fetcher = useCallback((signal: AbortSignal) => previewEdgeProxy(nodeId, signal), [nodeId]);
  const preview = useApi(fetcher);
  return (
    <>
      <LoadError what={t('the Nginx preview')} error={preview.error} onRetry={preview.reload} />
      {preview.loading && !preview.data && <Spin />}
      {preview.data && (
        <>
          {preview.data.problems.length > 0 && (
            <Alert
              type="warning"
              showIcon
              title={t('Some hosts cannot be served by Nginx')}
              description={preview.data.problems.map((problem, index) => (
                <div key={index}>
                  {problem.name}: {problem.message}
                </div>
              ))}
            />
          )}
          <CodeBlock title="orbita-stream.conf" text={preview.data.stream_conf} />
          <CodeBlock title="orbita-http.conf" text={preview.data.http_conf} />
        </>
      )}
    </>
  );
}

/** Lets the admin choose a server and shows its stream and http configuration. */
export function EdgeProxyPreviewPanel() {
  const { t } = useI18n();
  const nodes = useApi(listNodes);
  const [nodeId, setNodeId] = useState('');
  return (
    <Flex vertical gap="middle">
      <Typography.Text type="secondary">
        {t('Shows the saved settings, also while the Edge Proxy is off.')}
      </Typography.Text>
      <LoadError what={t('nodes')} error={nodes.error} onRetry={nodes.reload} />
      <Select
        aria-label={t('Node')}
        value={nodeId}
        onChange={setNodeId}
        options={[
          { value: '', label: t('Machine of the panel') },
          ...(nodes.data ?? []).map((node) => ({ value: node.id, label: node.name })),
        ]}
        style={{ maxWidth: 360 }}
      />
      {/* The key drops the files of the previous server at once instead of showing them under
          the name of the new one. */}
      <Preview key={nodeId} nodeId={nodeId} />
    </Flex>
  );
}
