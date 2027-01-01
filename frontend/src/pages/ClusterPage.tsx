// Cluster page: the masters with their election state, adding, ranking and removing them, the
// manual transfer of the leadership, and the backups of the panel state.
//
// Data flow: the masters are polled, because the leader can change without any admin action. The
// backups are a card of their own (BackupsCard), which the settings of the panel show as well. The
// API enforces the permissions and that all masters are online, the page merely disables controls.
import { PlusOutlined, SwapOutlined } from '@ant-design/icons';
import { Alert, App, Button, Card, Flex, InputNumber, Popconfirm, Space, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { useRef, useState } from 'react';
import { deleteMaster, errorMessage, listMasters, transferLeadership, updateMasterPriority } from '../api/client';
import type { MasterNode, MasterRole } from '../api/client';
import { AddMasterModal, MAX_PRIORITY } from '../components/AddMasterModal';
import { BackupsCard } from '../components/BackupsCard';
import { DeleteButton } from '../components/DeleteButton';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';
import { isOwner, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

const POLL_MS = 5000;

const ROLE_TAGS: Record<MasterRole, { label: MessageKey; color: string }> = {
  leader: { label: 'LEADER', color: 'green' },
  standby: { label: 'STANDBY', color: 'blue' },
  witness: { label: 'WITNESS', color: 'default' },
};

interface PriorityInputProps {
  master: MasterNode;
  disabled: boolean;
  /** Called with the changed master. */
  onSaved: (master: MasterNode) => void;
}

/** Saves the priority with Enter or when the field loses the focus; Escape discards the input. */
function PriorityInput({ master, disabled, onSaved }: PriorityInputProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  // Null unless the admin is typing, so that polling does not overwrite the input.
  const [draft, setDraft] = useState<number | null>(null);
  // The field corrects a number out of range only after onBlur, so save() runs a moment later and
  // must not read the draft of an old render.
  const latest = useRef<number | null>(null);
  const [saving, setSaving] = useState(false);

  const change = (value: number | null) => {
    latest.current = value;
    setDraft(value);
  };

  const save = async () => {
    const priority = latest.current;
    if (priority === null || priority === master.priority) {
      change(null);
      return;
    }
    setSaving(true);
    try {
      onSaved(await updateMasterPriority(master.id, priority));
      message.success(t('Priority of {name} saved', { name: master.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    change(null);
    setSaving(false);
  };

  return (
    <InputNumber
      size="small"
      aria-label={t('Priority of {name}', { name: master.name })}
      min={0}
      max={MAX_PRIORITY}
      precision={0}
      style={{ width: 90 }}
      value={draft ?? master.priority}
      disabled={disabled || saving}
      onChange={change}
      // Leaving the field saves, so Enter cannot send the same change twice.
      onPressEnter={(event) => (event.target as HTMLInputElement).blur()}
      onKeyDown={(event) => {
        if (event.key === 'Escape') change(null);
      }}
      onBlur={() => window.setTimeout(() => void save())}
    />
  );
}

export function ClusterPage() {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const owner = isOwner(useSession());
  const masters = useApi(listMasters, POLL_MS);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);

  const offline = masters.data?.filter((master) => !master.healthy) ?? [];
  // Unknown until the list has loaded, and then the API decides.
  const changeable = owner && masters.data !== undefined && offline.length === 0;

  const transfer = async (master: MasterNode) => {
    setBusyId(master.id);
    try {
      const leader = await transferLeadership(master.id);
      message.success(t('{name} is now the leader', { name: leader.name }));
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
    // Also after a failure, which usually means that the state on screen is outdated.
    masters.reload();
  };

  const removeMaster = async (master: MasterNode) => {
    try {
      await deleteMaster(master.id);
      message.success(t('Deleted {name}', { name: master.name }));
    } catch (error) {
      message.error(errorMessage(error));
    }
    masters.reload();
  };

  const columns: TableProps<MasterNode>['columns'] = [
    { title: t('Name'), dataIndex: 'name' },
    { title: t('Address'), dataIndex: 'address', render: (address: string) => address || '—' },
    {
      title: t('Priority'),
      dataIndex: 'priority',
      // A witness never takes part in the election.
      render: (_, master) =>
        master.role === 'witness' ? (
          '—'
        ) : (
          <PriorityInput
            master={master}
            disabled={!changeable}
            onSaved={(saved) => {
              masters.setData((list) => list?.map((item) => (item.id === saved.id ? saved : item)));
              masters.reload(); // the order may have changed
            }}
          />
        ),
    },
    {
      title: t('Role'),
      dataIndex: 'role',
      render: (role: MasterRole) => <Tag color={ROLE_TAGS[role].color}>{t(ROLE_TAGS[role].label)}</Tag>,
    },
    {
      title: t('Health'),
      dataIndex: 'healthy',
      render: (healthy: boolean) => (
        <Tag color={healthy ? 'success' : 'error'}>{healthy ? t('Healthy') : t('No heartbeat')}</Tag>
      ),
    },
    {
      title: t('Patroni lag'),
      dataIndex: 'replication_lag_ms',
      // Only a replica can be behind.
      render: (lag: number, master) => (master.role === 'standby' ? t('{ms} ms', { ms: lag }) : '—'),
    },
    {
      title: t('Last heartbeat'),
      dataIndex: 'last_heartbeat_at',
      render: (at: string | null) => (at ? new Date(at).toLocaleString(locale) : t('Never')),
    },
    {
      title: '',
      key: 'actions',
      render: (_, master) => {
        if (master.role === 'leader') return null;
        // One at a time, so that a second click cannot overtake the first.
        const disabled = !owner || !master.healthy || busyId !== null;
        return (
          <Space>
            {master.role === 'standby' && (
              <Popconfirm
                title={t('Make {name} the leader?', { name: master.name })}
                description={t('It keeps leading regardless of priorities until it fails. The database primary does not change.')}
                okText={t('Transfer')}
                disabled={disabled}
                onConfirm={() => transfer(master)}
              >
                <Button size="small" icon={<SwapOutlined />} disabled={disabled} loading={busyId === master.id}>
                  {t('Transfer leadership')}
                </Button>
              </Popconfirm>
            )}
            <DeleteButton
              name={master.name}
              description={t('It can no longer report to the cluster. Orbita stays installed on its server.')}
              // An offline master can always go, or a lost one would block every change for good.
              disabled={!owner || (master.healthy && offline.length > 0)}
              onConfirm={() => removeMaster(master)}
            />
          </Space>
        );
      },
    },
  ];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('masters')} error={masters.error} onRetry={masters.reload} />
      {offline.length > 0 && (
        <Alert
          type="warning"
          showIcon
          title={t('Not all master panels are online: {names}', { names: offline.map(({ name }) => name).join(', ') })}
          description={t('Adding a master panel or changing priorities requires ALL master panels to be online. Bring these back or delete them. A new master panel counts as offline until its install command has finished.')}
        />
      )}
      <Card
        title={t('Masters')}
        extra={
          owner && (
            <Button type="primary" icon={<PlusOutlined />} disabled={!changeable} onClick={() => setAdding(true)}>
              {t('Add master panel')}
            </Button>
          )
        }
      >
        <Table<MasterNode>
          rowKey="id"
          columns={columns}
          dataSource={masters.data ?? []}
          // Not for every poll, which would make the table flicker.
          loading={masters.loading && !masters.data}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
      <BackupsCard />
      {adding && (
        <AddMasterModal masters={masters.data ?? []} onCreated={masters.reload} onClose={() => setAdding(false)} />
      )}
    </Flex>
  );
}
