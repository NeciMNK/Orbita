// Field for the connections that are bound to a squad or a user.
//
// Boundary: the list only selects what subscriptions contain. An empty list means no limit, not "no
// connections", so the field says so itself.
import { Button, Flex, Select, Space, Typography } from 'antd';
import type { Host } from '../api/client';
import { useI18n } from '../i18n';

interface HostSelectProps {
  /** Undefined until loaded. The field is then locked, as bare IDs tell nobody anything. */
  hosts: Host[] | undefined;
  /** The rest is injected by Form.Item. */
  id?: string;
  value?: string[];
  onChange?: (value: string[]) => void;
}

/** Multi-select of hosts with buttons for all and none, for use in a Form.Item. */
export function HostSelect({ hosts, id, value = [], onChange }: HostSelectProps) {
  const { t } = useI18n();
  return (
    <Flex vertical gap="small">
      <Select
        id={id} // connects the label with the input
        mode="multiple"
        allowClear
        value={value}
        onChange={onChange}
        disabled={!hosts}
        placeholder={t('All connections')}
        showSearch={{ optionFilterProp: 'label' }}
        options={hosts?.map((host) => ({ value: host.id, label: `${host.name} (${host.inbound.protocol})` }))}
      />
      <Space wrap>
        <Button size="small" disabled={!hosts?.length} onClick={() => onChange?.((hosts ?? []).map((host) => host.id))}>
          {t('Select all')}
        </Button>
        <Button size="small" disabled={!hosts || value.length === 0} onClick={() => onChange?.([])}>
          {t('Clear all')}
        </Button>
        <Typography.Text type="secondary">{t('Empty means no limit')}</Typography.Text>
      </Space>
    </Flex>
  );
}
