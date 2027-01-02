// API docs page: a searchable list of the operations in api/openapi.yaml. The file is bundled at
// build time, so the list always matches the version of the panel UI.
import { Card, Flex, Input, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { BASE_URL } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { parseOperations } from '../openapi';
import type { Operation } from '../openapi';

const METHOD_COLORS: Record<string, string> = { GET: 'blue', POST: 'green', PUT: 'orange', DELETE: 'red' };

// Loaded on demand: the file is large, and few admins open this page.
async function loadOperations(): Promise<Operation[]> {
  const { default: yaml } = await import('../../../api/openapi.yaml?raw');
  return parseOperations(yaml);
}

export function ApiDocsPage() {
  const { t } = useI18n();
  const operations = useApi(loadOperations);
  const [query, setQuery] = useState('');
  const needle = query.trim().toLowerCase();
  const found = (operations.data ?? []).filter(({ method, path, summary }) =>
    `${method} ${BASE_URL}${path} ${summary}`.toLowerCase().includes(needle),
  );

  const columns: TableProps<Operation>['columns'] = [
    {
      title: t('Method'),
      dataIndex: 'method',
      render: (method: string) => <Tag color={METHOD_COLORS[method]}>{method}</Tag>,
    },
    { title: t('Path'), dataIndex: 'path', render: (path: string) => <Typography.Text code>{path}</Typography.Text> },
    { title: t('Summary'), dataIndex: 'summary' },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the API description')} error={operations.error} onRetry={operations.reload} />
      <Card title={t('REST API reference')} extra={<Tag>{t('Operations: {count}', { count: found.length })}</Tag>}>
        <Typography.Paragraph type="secondary">
          {t('All paths start with {base}. Descriptions come from api/openapi.yaml.', { base: BASE_URL })}
        </Typography.Paragraph>
        <Input.Search
          allowClear
          value={query}
          placeholder={t('Filter by path or description')}
          aria-label={t('Filter by path or description')}
          onChange={(event) => setQuery(event.target.value)}
          style={{ marginBottom: 16, maxWidth: 480 }}
        />
        <Table<Operation>
          size="small"
          rowKey={({ method, path }) => `${method} ${path}`}
          columns={columns}
          dataSource={found}
          loading={operations.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
