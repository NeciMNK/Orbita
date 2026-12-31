// Summary of the subscription formats. The rules live in the subscription server
// (internal/subserver/ua.go), which has no API for them, so change the table together with it.
import { Card, Flex, Table, Tag, Typography } from 'antd';
import type { TableProps } from 'antd';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

interface SubFormat {
  /** Value of the "format" parameter. */
  id: string;
  name: MessageKey;
  apps: string[];
  note: MessageKey;
}

const FORMATS: SubFormat[] = [
  {
    id: 'xray',
    name: 'Xray JSON',
    apps: ['Happ', 'INCY', 'v2rayN', 'v2rayNG', 'v2RayTun'],
    note: 'Full profiles with automatic selection and relay failover',
  },
  {
    id: 'singbox',
    name: 'Sing-box',
    apps: ['Hiddify', 'SFA', 'SFI', 'SFM', 'sing-box'],
    note: 'Without XHTTP connections',
  },
  {
    id: 'clash',
    name: 'Clash / Mihomo',
    apps: ['Clash', 'FlClash', 'mihomo'],
    note: 'Without XHTTP connections',
  },
  {
    id: 'uri',
    name: 'Link list (Base64)',
    apps: ['Shadowrocket', 'Streisand'],
    note: 'Also for all unknown apps',
  },
];

/** Lists which app gets which format. */
export function SubFormatsCard() {
  const { t } = useI18n();
  const columns: TableProps<SubFormat>['columns'] = [
    { title: t('Format'), dataIndex: 'name', render: (name: MessageKey) => t(name) },
    {
      title: t('Apps'),
      dataIndex: 'apps',
      render: (apps: string[]) => (
        <Flex wrap gap={4}>
          {apps.map((app) => (
            <Tag key={app}>{app}</Tag>
          ))}
        </Flex>
      ),
    },
    {
      title: t('Parameter'),
      dataIndex: 'id',
      render: (id: string) => <Typography.Text code>{`?format=${id}`}</Typography.Text>,
    },
    { title: t('Note'), dataIndex: 'note', render: (note: MessageKey) => t(note) },
  ];
  return (
    <Card title={t('Supported formats')}>
      <Typography.Paragraph type="secondary">
        {t('The server recognizes the app by its User-Agent. The parameter in the link overrides that.')}
      </Typography.Paragraph>
      <Table<SubFormat>
        size="small"
        rowKey="id"
        columns={columns}
        dataSource={FORMATS}
        pagination={false}
        scroll={{ x: 'max-content' }}
      />
    </Card>
  );
}
