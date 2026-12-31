// Small button for table rows that deletes something after a confirmation.
import { DeleteOutlined } from '@ant-design/icons';
import { Button, Popconfirm } from 'antd';
import { useI18n } from '../i18n';

interface DeleteButtonProps {
  /** What is deleted, shown in the question. */
  name: string;
  description?: string;
  disabled: boolean;
  onConfirm: () => Promise<void>;
}

/** Calls onConfirm only after the admin has confirmed the deletion. */
export function DeleteButton({ name, description, disabled, onConfirm }: DeleteButtonProps) {
  const { t } = useI18n();
  return (
    <Popconfirm
      title={t('Delete {name}?', { name: name })}
      description={description}
      okText={t('Delete')}
      okButtonProps={{ danger: true }}
      disabled={disabled}
      onConfirm={onConfirm}
    >
      <Button size="small" danger icon={<DeleteOutlined />} disabled={disabled} aria-label={t('Delete {name}', { name: name })} />
    </Popconfirm>
  );
}
