// Reality target with the SNI scanner: tests the typed site, or finds suitable ones.
//
// Data flow: the panel performs the TLS handshakes (/tools/scan-sni, /tools/find-sni). Choosing a
// result hands it to the wizard, which fills in target and SNI. Nothing is chosen automatically,
// because the fastest site is not necessarily a plausible neighbour of the node.
import { AimOutlined, SearchOutlined } from '@ant-design/icons';
import { Alert, Button, Form, Input, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { FormRule, TableProps } from 'antd';
import { useEffect, useRef, useState } from 'react';
import { errorMessage, findSNI, scanSNI } from '../api/client';
import type { SNIScanResult } from '../api/client';
import { useI18n } from '../i18n';

interface RealityTargetFieldProps {
  name: string[];
  rules: FormRule[];
  /** Current value of the field. */
  target: string;
  onPick: (result: SNIScanResult) => void;
}

/** The form field for the target together with the scan buttons and their results. */
export function RealityTargetField({ name, rules, target, onPick }: RealityTargetFieldProps) {
  const { t } = useI18n();
  const [busy, setBusy] = useState<'scan' | 'find' | null>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [results, setResults] = useState<SNIScanResult[] | undefined>(undefined);
  // A scan takes seconds. Its result must not be stored after the wizard was closed.
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const run = async (kind: 'scan' | 'find') => {
    setBusy(kind);
    setError(undefined);
    try {
      const found = kind === 'scan' ? [await scanSNI(target.trim())] : await findSNI();
      if (mounted.current) setResults(found);
    } catch (cause) {
      if (mounted.current) setError(errorMessage(cause));
    } finally {
      if (mounted.current) setBusy(null);
    }
  };

  // Words as well as colors, because color alone is not accessible.
  const check = (passed: boolean) => <Tag color={passed ? 'success' : 'error'}>{passed ? t('yes') : t('no')}</Tag>;

  const columns: TableProps<SNIScanResult>['columns'] = [
    {
      title: t('Target'),
      dataIndex: 'target',
      render: (site: string, { error: problem }) => (
        <>
          {site}
          {problem && (
            <Typography.Text type="danger" style={{ display: 'block' }}>
              {problem}
            </Typography.Text>
          )}
        </>
      ),
    },
    {
      title: 'Reality',
      dataIndex: 'reality_suitable',
      render: (suitable: boolean) => (
        <Tag color={suitable ? 'success' : 'default'}>{suitable ? t('Suitable') : t('Not suitable')}</Tag>
      ),
    },
    { title: 'TLS 1.3', dataIndex: 'tls13', render: check },
    { title: 'H2', dataIndex: 'h2', render: check },
    { title: 'X25519', dataIndex: 'x25519', render: check },
    {
      title: t('Certificate'),
      dataIndex: 'cert_valid',
      render: (valid: boolean, { issuer }) => <Tooltip title={issuer}>{check(valid)}</Tooltip>,
    },
    {
      title: t('Latency'),
      dataIndex: 'latency_ms',
      render: (ms: number) => (ms > 0 ? t('{ms} ms', { ms }) : '—'),
    },
    {
      title: '',
      key: 'use',
      // The whole row is clickable; the button makes the same action available to the keyboard.
      render: (_, result) => (
        <Button
          size="small"
          disabled={result.error !== ''}
          aria-label={t('Use {target}', { target: result.target })}
          onClick={(event) => {
            event.stopPropagation();
            onPick(result);
          }}
        >
          {t('Use')}
        </Button>
      ),
    },
  ];

  return (
    <>
      <Form.Item
        label={t('Target')}
        required
        extra={`${t('Real site that visitors without a key see, as host:port')}. ${t('The check runs from the panel, not from the node.')}`}
      >
        <Space.Compact style={{ width: '100%' }}>
          <Form.Item name={name} noStyle rules={rules} normalize={(value: string) => value.trim()}>
            <Input autoComplete="off" placeholder="www.example.com:443" aria-label={t('Target')} />
          </Form.Item>
          <Button
            icon={<SearchOutlined />}
            loading={busy === 'scan'}
            disabled={target.trim() === '' || busy !== null}
            onClick={() => void run('scan')}
          >
            {t('Scan')}
          </Button>
          <Button
            icon={<AimOutlined />}
            loading={busy === 'find'}
            disabled={busy !== null}
            onClick={() => void run('find')}
          >
            {t('Find targets')}
          </Button>
        </Space.Compact>
      </Form.Item>
      {error !== undefined && <Alert type="error" showIcon title={error} style={{ marginBottom: 24 }} />}
      {results && (
        <Table<SNIScanResult>
          size="small"
          rowKey="target"
          title={() => t('Choose a row to use it as target and SNI')}
          columns={columns}
          dataSource={results}
          loading={busy !== null}
          pagination={false}
          scroll={{ x: 'max-content' }}
          style={{ marginBottom: 24 }}
          onRow={(result) =>
            // A site that could not be reached cannot serve as target.
            result.error === '' ? { onClick: () => onPick(result), style: { cursor: 'pointer' } } : {}
          }
        />
      )}
    </>
  );
}
