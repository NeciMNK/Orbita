// Import of users from another panel: a JSON bundle is checked by a dry run, whose result has to be
// seen before the import itself can start.
//
// Data flow: the bundle is pasted or read from a file, parsed here and sent to the server, which
// validates it. The report belongs to exactly the bundle that was checked, so any change of the
// input discards it. The bundle contains credentials: it stays in memory and is dropped after the
// import. Only owners may import; the API enforces that.
import { FileTextOutlined, ImportOutlined, SafetyCertificateOutlined, UploadOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Flex, Input, Popconfirm, Statistic, Table, Tag, Typography, Upload } from 'antd';
import type { TableProps } from 'antd';
import { useState } from 'react';
import { errorMessage, importApply, importDryRun } from '../api/client';
import type { ImportBundle, ImportOutcome, ImportReport, ImportResult } from '../api/client';
import { formatBytes } from '../format';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

const MAX_BUNDLE_BYTES = 32 * 2 ** 20; // enforced by the API

const EXAMPLE = `{
  "version": 1,
  "users": [
    {
      "username": "alice",
      "vless_uuid": "00000000-0000-4000-8000-000000000000",
      "sub_token": "...",
      "expire_at": "2030-01-31T00:00:00Z",
      "traffic_limit_bytes": 0
    }
  ]
}`;

const OUTCOMES: Record<ImportOutcome, { label: MessageKey; color: string }> = {
  create: { label: 'New', color: 'success' },
  exists: { label: 'Already exists', color: 'default' },
  conflict: { label: 'Conflict', color: 'warning' },
  invalid: { label: 'Invalid', color: 'error' },
};

/** Totals and the result of each user, for a dry run as well as for an import. */
function Report({ report }: { report: ImportReport }) {
  const { t } = useI18n();
  const dryRun = report.mode === 'dry_run';

  const columns: TableProps<ImportResult>['columns'] = [
    { title: '#', dataIndex: 'index', render: (index: number) => index + 1 },
    { title: t('Username'), dataIndex: 'username', render: (name: string) => name || '—' },
    {
      title: t('Result'),
      dataIndex: 'outcome',
      filters: Object.entries(OUTCOMES).map(([value, { label }]) => ({ value, text: t(label) })),
      onFilter: (value, { outcome }) => outcome === value,
      render: (outcome: ImportOutcome) => (
        <Tag color={OUTCOMES[outcome].color}>
          {!dryRun && outcome === 'create' ? t('Imported') : t(OUTCOMES[outcome].label)}
        </Tag>
      ),
    },
    {
      title: t('Subscription unchanged'),
      dataIndex: 'parity_ok',
      render: (ok: boolean) => <Tag color={ok ? 'success' : 'error'}>{ok ? t('yes') : t('no')}</Tag>,
    },
    {
      title: t('Details'),
      key: 'details',
      render: (_, { reason, differences }) => (
        <Flex vertical>
          {reason && <span>{reason}</span>}
          {differences.length > 0 && <span>{t('Differs in: {fields}', { fields: differences.join(', ') })}</span>}
        </Flex>
      ),
    },
  ];

  return (
    <Card title={dryRun ? t('Preview: nothing has been changed yet') : t('Import result')}>
      <Flex vertical gap="middle">
        <Alert
          type={report.parity_ok ? 'success' : 'warning'}
          showIcon
          title={
            report.parity_ok
              ? t('All users keep their subscription (parity_ok)')
              : t('Not all users keep their subscription as it was')
          }
          description={
            report.parity_ok ? undefined : t('Conflicting and invalid users are skipped. The table shows the reasons.')
          }
        />
        <Flex wrap gap="large">
          <Statistic title={t('Total')} value={report.total} />
          <Statistic title={dryRun ? t('To be created') : t('Imported')} value={report.created} />
          <Statistic title={t('Already exist')} value={report.existing} />
          <Statistic title={t('Conflicts')} value={report.conflicts} />
          <Statistic title={t('Invalid')} value={report.invalid} />
        </Flex>
        <Table<ImportResult>
          size="small"
          rowKey="index"
          columns={columns}
          dataSource={report.results}
          pagination={{ defaultPageSize: 20, hideOnSinglePage: true }}
          scroll={{ x: 'max-content' }}
        />
      </Flex>
    </Card>
  );
}

/** Takes a bundle, previews the import and applies it after a confirmation. */
export function ImportMigrationCard() {
  const { t } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const [text, setText] = useState('');
  // A file may have 32 MiB, which would freeze a text field. It is kept apart and shown by name.
  const [file, setFile] = useState<{ name: string; size: number; text: string } | null>(null);
  const [checked, setChecked] = useState<{ bundle: ImportBundle; report: ImportReport } | null>(null);
  const [result, setResult] = useState<ImportReport | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<'reading' | 'checking' | 'importing' | null>(null);

  const source = file ? file.text : text;

  const discardResults = () => {
    setChecked(null);
    setResult(null);
    setError(null);
  };

  const readFile = async (chosen: File) => {
    discardResults();
    if (chosen.size > MAX_BUNDLE_BYTES) {
      setError(t('The file is larger than {size}', { size: formatBytes(MAX_BUNDLE_BYTES) }));
      return;
    }
    setBusy('reading');
    try {
      setFile({ name: chosen.name, size: chosen.size, text: await chosen.text() });
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(null);
    }
  };

  const check = async () => {
    discardResults();
    let bundle: ImportBundle;
    try {
      // Some editors put a byte order mark in front, which JSON does not allow. The server checks
      // the structure.
      bundle = JSON.parse(source.replace(/^\uFEFF/, '')) as ImportBundle;
    } catch (cause) {
      setError(t('This is not valid JSON: {reason}', { reason: errorMessage(cause) }));
      return;
    }
    setBusy('checking');
    try {
      setChecked({ bundle, report: await importDryRun(bundle) });
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(null);
    }
  };

  const apply = async ({ bundle }: { bundle: ImportBundle }) => {
    setBusy('importing');
    setError(null);
    try {
      const report = await importApply(bundle);
      setResult(report);
      setChecked(null);
      setText('');
      setFile(null);
      message.success(t('Users imported: {count}', { count: report.created }));
    } catch (cause) {
      // The preview stays: existing users are skipped, so the import can simply be repeated.
      setError(errorMessage(cause));
    } finally {
      setBusy(null);
    }
  };

  const report = result ?? checked?.report;

  return (
    <Flex vertical gap="middle">
      {!owner && <Alert type="warning" showIcon title={t('Only owners can import users')} />}
      <Card title={t('Import / migration')}>
        <Flex vertical gap="middle">
          <Typography.Text type="secondary">
            {t('Takes over users from another panel together with their UUIDs and subscription tokens, so that their links keep working. Existing users are never changed.')}
          </Typography.Text>
          {file ? (
            <div>
              <Tag
                icon={<FileTextOutlined />}
                closable={busy === null}
                onClose={() => {
                  setFile(null);
                  discardResults();
                }}
              >
                {file.name} ({formatBytes(file.size)})
              </Tag>
            </div>
          ) : (
            <Input.TextArea
              aria-label={t('JSON bundle')}
              value={text}
              disabled={!owner || busy !== null}
              placeholder={EXAMPLE}
              autoSize={{ minRows: 12, maxRows: 20 }}
              spellCheck={false}
              autoComplete="off"
              style={{ fontFamily: 'monospace' }}
              onChange={(event) => {
                setText(event.target.value);
                discardResults();
              }}
            />
          )}
          {error !== null && <Alert type="error" showIcon title={t('The import failed')} description={error} />}
          <Flex wrap gap="small">
            <Upload
              accept=".json,application/json"
              showUploadList={false}
              disabled={!owner || busy !== null}
              beforeUpload={(chosen) => {
                void readFile(chosen);
                return false; // the component must not send the file itself
              }}
            >
              <Button icon={<UploadOutlined />} loading={busy === 'reading'} disabled={!owner || busy !== null}>
                {t('Choose a JSON file')}
              </Button>
            </Upload>
            <Button
              type={checked ? 'default' : 'primary'}
              icon={<SafetyCertificateOutlined />}
              loading={busy === 'checking'}
              disabled={!owner || busy !== null || source.trim() === ''}
              onClick={() => void check()}
            >
              {t('Check (dry run)')}
            </Button>
            {checked && (
              <Popconfirm
                title={t('Import {count} users?', { count: checked.report.created })}
                description={t('Users to be skipped: {count}', {
                  count: checked.report.total - checked.report.created,
                })}
                okText={t('Import')}
                disabled={!owner || busy !== null || checked.report.created === 0}
                // Not returned: the dialog would stay open during the whole import.
                onConfirm={() => void apply(checked)}
              >
                <Button
                  type="primary"
                  icon={<ImportOutlined />}
                  loading={busy === 'importing'}
                  disabled={!owner || busy !== null || checked.report.created === 0}
                >
                  {t('Import')}
                </Button>
              </Popconfirm>
            )}
          </Flex>
        </Flex>
      </Card>
      {/* The key resets page and filter of the table, which belong to the previous report. */}
      {report && <Report key={report.mode} report={report} />}
    </Flex>
  );
}
