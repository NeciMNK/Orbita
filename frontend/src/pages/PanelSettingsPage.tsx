// Settings of the panel itself in one place: updates, the outbound proxy, the Edge Proxy and the
// subscriptions.
//
// Data flow: each tab loads its own data when it is opened first. Apart from the updates, the tabs
// show the same cards as the pages for certificates and subscriptions, so a setting has only one
// implementation. The API enforces the permissions.
import { Alert, Card, Descriptions, Flex, Tabs, Tag, Typography } from 'antd';
import { getSubSettings } from '../api/client';
import { EdgeProxyCard } from '../components/EdgeProxyCard';
import { LoadError } from '../components/LoadError';
import { PanelProxyCard } from '../components/PanelProxyCard';
import { SubSettingsCard } from '../components/SubSettingsCard';
import { UpdateActions } from '../components/UpdateActions';
import { useApi } from '../hooks/useApi';
import { navigate, useHash } from '../hooks/useHash';
import { useUpdate } from '../hooks/useUpdate';
import { useI18n } from '../i18n';

function UpdatesTab() {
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

function SubscriptionsTab() {
  return <SubSettingsCard settings={useApi(getSubSettings)} />;
}

const TABS = ['updates', 'proxy', 'edge-proxy', 'subscriptions'];

export function PanelSettingsPage() {
  const { t } = useI18n();
  const { section } = useHash();
  return (
    <Tabs
      // The tab is part of the URL, so that the quick search and the dashboard can open it.
      activeKey={TABS.includes(section) ? section : TABS[0]}
      onChange={(key) => navigate(`settings/${key}`)}
      items={[
        { key: 'updates', label: t('GitHub updates'), children: <UpdatesTab /> },
        { key: 'proxy', label: t('Panel outbound proxy'), children: <PanelProxyCard /> },
        { key: 'edge-proxy', label: t('Edge Proxy (Ports 443 / 80)'), children: <EdgeProxyCard /> },
        { key: 'subscriptions', label: t('Subscriptions'), children: <SubscriptionsTab /> },
      ]}
    />
  );
}
