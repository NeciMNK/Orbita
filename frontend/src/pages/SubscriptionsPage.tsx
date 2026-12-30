import { Card, Descriptions, Flex, Table, Tag } from 'antd';
import type { TableProps } from 'antd';
import { getSubSettings, listRoutingPresets } from '../api/client';
import type { RoutingPreset } from '../api/client';
import { LoadError } from '../components/LoadError';
import { useApi } from '../hooks/useApi';

function OnOff({ value }: { value: boolean }) {
  return <Tag color={value ? 'success' : 'default'}>{value ? 'On' : 'Off'}</Tag>;
}

const presetColumns: TableProps<RoutingPreset>['columns'] = [
  { title: 'Name', dataIndex: 'name' },
  { title: 'Regional profile', dataIndex: 'regional_profile' },
  {
    title: 'Block QUIC (UDP 443)',
    dataIndex: 'block_quic_udp443',
    render: (value: boolean) => <OnOff value={value} />,
  },
  {
    title: 'Local traffic direct',
    dataIndex: 'direct_local_default',
    render: (value: boolean) => <OnOff value={value} />,
  },
  {
    title: 'BitTorrent direct',
    dataIndex: 'bittorrent_direct',
    render: (value: boolean) => <OnOff value={value} />,
  },
  {
    title: 'Custom direct domains',
    dataIndex: 'custom_direct_domains',
    render: (domains: string[] | undefined) => domains?.join(', ') || '—',
  },
];

export function SubscriptionsPage() {
  const settings = useApi(getSubSettings);
  const presets = useApi(listRoutingPresets);

  return (
    <Flex vertical gap="middle">
      <LoadError what="subscription settings" error={settings.error} onRetry={settings.reload} />
      <LoadError what="routing presets" error={presets.error} onRetry={presets.reload} />

      <Card title="Subscription settings" loading={settings.loading}>
        {settings.data && (
          <Descriptions
            column={{ xs: 1, lg: 2 }}
            items={[
              { key: 'title', label: 'Profile title', children: settings.data.profile_title },
              { key: 'announce', label: 'Announcement', children: settings.data.announce_text || '—' },
              { key: 'support', label: 'Support URL', children: settings.data.support_url || '—' },
              { key: 'web', label: 'Web page URL', children: settings.data.web_page_url || '—' },
              {
                key: 'interval',
                label: 'Update interval',
                children: `${settings.data.update_interval_hours} h`,
              },
              {
                key: 'shuffle',
                label: 'Shuffle hosts',
                children: <OnOff value={settings.data.shuffle_enabled} />,
              },
              { key: 'version', label: 'Data version', children: settings.data.data_version },
            ]}
          />
        )}
      </Card>

      <Card title="Routing presets">
        <Table<RoutingPreset>
          rowKey="id"
          columns={presetColumns}
          dataSource={presets.data ?? []}
          loading={presets.loading}
          pagination={false}
          scroll={{ x: 'max-content' }}
        />
      </Card>
    </Flex>
  );
}
