// Card about updates of the panel: installed and latest version, release notes and the actions.
//
// Data flow: useUpdate polls the cached result of the server, which searches for releases itself.
import { Alert, Card, Descriptions, Flex, Tag, Typography } from 'antd';
import { useUpdate } from '../hooks/useUpdate';
import { useI18n } from '../i18n';
import { LoadError } from './LoadError';
import { UpdateActions } from './UpdateActions';

/** Shows the update status, including why the latest check failed. */
export function UpdatesCard() {
  const { t, locale } = useI18n();
  const state = useUpdate();
  const { error, data: status, loading, reload } = state.update;
  const date = (text: string | null) => (text ? new Date(text).toLocaleString(locale) : '—');
  return (
    <Flex vertical gap="middle">
      <LoadError what={t('the update status')} error={error} onRetry={reload} />
      {status?.restart_required && (
        <Alert type="warning" showIcon title={t('An update is installed. Restart the panel to use it.')} />
      )}
      {status?.last_error && (
        <Alert type="error" showIcon title={t('The latest check for updates failed')} description={status.last_error} />
      )}
      <Card title={t('GitHub updates')} loading={loading && !status} extra={<UpdateActions state={state} />}>
        {status && (
          <>
            <Descriptions
              column={{ xs: 1, lg: 2 }}
              items={[
                { key: 'current', label: t('Current version'), children: status.current_version },
                {
                  key: 'latest',
                  label: t('Latest version'),
                  children: status.latest_version ? (
                    <Flex wrap gap="small">
                      {status.latest_version}
                      <Tag color={status.update_available ? 'warning' : 'success'}>
                        {status.update_available ? t('Update available') : t('Up to date')}
                      </Tag>
                    </Flex>
                  ) : (
                    t('Not checked yet')
                  ),
                },
                { key: 'published', label: t('Published'), children: date(status.published_at) },
                { key: 'checked', label: t('Last checked'), children: date(status.checked_at) },
              ]}
            />
            {status.release_notes && (
              <>
                <Typography.Title level={5}>{t('Release notes')}</Typography.Title>
                {/* As plain text: rendering foreign Markdown would need a sanitizer. */}
                <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', maxHeight: 360, overflow: 'auto' }}>
                  {status.release_notes}
                </Typography.Paragraph>
              </>
            )}
            {status.release_url && (
              <Typography.Link href={status.release_url} target="_blank" rel="noopener noreferrer">
                {t('Open the release on GitHub')}
              </Typography.Link>
            )}
          </>
        )}
      </Card>
    </Flex>
  );
}
