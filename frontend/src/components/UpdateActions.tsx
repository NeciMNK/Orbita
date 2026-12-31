// Buttons for updates of the panel, used by the dashboard and the settings page. The API enforces
// the permissions; the buttons are merely disabled or hidden without them.
import { CloudDownloadOutlined, SyncOutlined } from '@ant-design/icons';
import { Button, Popconfirm, Space } from 'antd';
import type { UpdateState } from '../hooks/useUpdate';
import { canWrite, isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';

interface UpdateActionsProps {
  state: UpdateState;
  size?: 'small' | 'middle';
}

/** Offers a check for updates and, if there is one, its installation after a confirmation. */
export function UpdateActions({ state, size = 'middle' }: UpdateActionsProps) {
  const { t } = useI18n();
  const session = useSession();
  const { update, checking, applying, check, apply } = state;
  const status = update.data;
  return (
    <Space wrap>
      <Button
        size={size}
        icon={<SyncOutlined />}
        loading={checking}
        disabled={!canWrite(session) || applying}
        onClick={() => void check()}
      >
        {t('Check for updates')}
      </Button>
      {status?.update_available && !status.restart_required && isOwner(session) && (
        <Popconfirm
          title={t('Update the panel to {version}?', { version: status.latest_version })}
          description={t('The panel is unavailable for some seconds, and all admins have to log in again. VPN connections are not affected.')}
          okText={t('Update panel')}
          // Not returned: the dialog would stay open during the whole download.
          onConfirm={() => void apply()}
        >
          <Button size={size} type="primary" icon={<CloudDownloadOutlined />} loading={applying} disabled={checking}>
            {t('Update panel')}
          </Button>
        </Popconfirm>
      )}
    </Space>
  );
}
