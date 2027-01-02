// Card for the web site that nodes show to visitors who do not belong to the VPN.
//
// Data flow: an owner uploads an archive, the API checks it completely, and the agents fetch it by
// themselves. The card shows what is stored on the panel, not what each node has deployed. The API
// enforces the permissions; the card merely disables buttons.
import { UploadOutlined } from '@ant-design/icons';
import { App, Button, Card, Descriptions, Flex, Typography, Upload } from 'antd';
import { useState } from 'react';
import { deleteDecoySite, errorMessage, getDecoySite, uploadDecoySite } from '../api/client';
import { formatBytes } from '../format';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { DeleteButton } from './DeleteButton';
import { LoadError } from './LoadError';

const MAX_BYTES = 20 * 1024 * 1024; // enforced by the API
const SHA_PREFIX = 12;

/** Shows, replaces and deletes the archive of the decoy site. */
export function DecoySiteCard() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const site = useApi(getDecoySite);
  const [uploading, setUploading] = useState(false);
  const max = formatBytes(MAX_BYTES);
  const current = site.data;

  const upload = async (file: File) => {
    // Saves the transfer: the API would refuse the archive only after receiving it.
    if (file.size > MAX_BYTES) {
      message.error(t('The archive is larger than {max}', { max }));
      return;
    }
    setUploading(true);
    try {
      site.setData(await uploadDecoySite(file));
      message.success(t('Decoy site uploaded'));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setUploading(false);
    }
  };

  const remove = async (name: string) => {
    try {
      await deleteDecoySite();
      message.success(t('Deleted {name}', { name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    site.reload();
  };

  return (
    <>
      <LoadError what={t('the decoy site')} error={site.error} onRetry={site.reload} />
      <Card title={t('Decoy site archive')} loading={!current && site.loading}>
        <Typography.Paragraph type="secondary">
          {t('The uploaded site is deployed automatically to all new and connected nodes whose agent manages Nginx, within about a minute. Visitors who open the server in a browser see it. If nothing is uploaded, this step is skipped and nodes show the built-in page.')}
        </Typography.Paragraph>
        <Flex vertical gap="middle">
          {current?.configured ? (
            <Descriptions
              size="small"
              column={1}
              bordered
              items={[
                { key: 'file', label: t('Archive'), children: current.filename },
                { key: 'size', label: t('Size'), children: formatBytes(current.size_bytes) },
                {
                  key: 'sha256',
                  label: 'SHA-256',
                  children: (
                    <Typography.Text code copyable={{ text: current.sha256 }}>
                      {current.sha256.slice(0, SHA_PREFIX)}…
                    </Typography.Text>
                  ),
                },
                {
                  key: 'uploaded',
                  label: t('Uploaded at'),
                  children: current.uploaded_at ? new Date(current.uploaded_at).toLocaleString(locale) : '—',
                },
              ]}
            />
          ) : (
            current && <Typography.Text>{t('No decoy site is uploaded')}</Typography.Text>
          )}
          <Flex align="center" gap="small">
            <Upload
              accept=".tar.gz,.tgz,.zip,.gz"
              showUploadList={false}
              disabled={!owner || uploading}
              beforeUpload={(file) => {
                void upload(file);
                return false; // sent by the API client, which adds the CSRF token
              }}
            >
              <Button icon={<UploadOutlined />} loading={uploading} disabled={!owner || uploading}>
                {current?.configured ? t('Replace archive') : t('Upload archive')}
              </Button>
            </Upload>
            {current?.configured && (
              <DeleteButton
                name={current.filename}
                description={t('Nodes keep the site that is already deployed. New nodes show the built-in page.')}
                disabled={!owner || uploading}
                onConfirm={() => remove(current.filename)}
              />
            )}
          </Flex>
          <Typography.Text type="secondary">
            {t('A .tar.gz, .tgz or .zip archive of at most {max} with index.html at the top, not in a subfolder. Links and absolute paths are not allowed.', { max })}
          </Typography.Text>
        </Flex>
      </Card>
    </>
  );
}
