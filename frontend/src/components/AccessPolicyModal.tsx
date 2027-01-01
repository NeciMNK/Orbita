// Dialog for who may use a node or a host, and the tag that shows it in tables.
//
// Data flow: the caller passes the current policy and the request that saves it. Users and squads
// are only loaded while the dialog is open.
//
// Boundary: an admin who is limited to some nodes may save a policy, but the API does not show them
// users and squads. They can therefore only switch the mode, and the stored lists are sent back.
import { Alert, App, Form, Modal, Radio, Select, Tag } from 'antd';
import { useState } from 'react';
import { errorMessage, listSquads, listUsers } from '../api/client';
import type { AccessPolicy, Squad, User } from '../api/client';
import { useApi } from '../hooks/useApi';
import { isScoped, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { LoadError } from './LoadError';

const noUsers = async (): Promise<User[]> => [];
const noSquads = async (): Promise<Squad[]> => [];

interface AccessPolicyModalProps {
  /** Name of the node or host. */
  name: string;
  policy: AccessPolicy;
  save: (policy: AccessPolicy) => Promise<unknown>;
  onClose: () => void;
  onSaved: () => void;
}

/** Edits an access policy. The lists are kept in the mode "all", so that one can switch back. */
export function AccessPolicyModal({ name, policy, save, onClose, onSaved }: AccessPolicyModalProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const scoped = isScoped(useSession());
  const users = useApi(scoped ? noUsers : listUsers);
  const squads = useApi(scoped ? noSquads : listSquads);
  const [form] = Form.useForm<AccessPolicy>();
  const [saving, setSaving] = useState(false);
  const mode = Form.useWatch('mode', form) ?? policy.mode;
  const userIds = Form.useWatch('allowed_user_ids', form) ?? policy.allowed_user_ids;
  const squadIds = Form.useWatch('allowed_squad_ids', form) ?? policy.allowed_squad_ids;
  const restricted = mode === 'allowlist';

  const submit = async (values: AccessPolicy) => {
    setSaving(true);
    try {
      await save(values);
      message.success(t('Saved {name}', { name }));
      onSaved();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  return (
    <Modal
      open
      title={t('Access to {name}', { name })}
      okText={t('Save')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <LoadError what={t('users')} error={users.error} onRetry={users.reload} />
      <LoadError what={t('squads')} error={squads.error} onRetry={squads.reload} />
      <Form<AccessPolicy> form={form} layout="vertical" initialValues={policy} onFinish={(values) => void submit(values)}>
        <Form.Item name="mode" label={t('Who may connect')}>
          <Radio.Group
            options={[
              { value: 'all', label: t('Everyone') },
              { value: 'allowlist', label: t('Only selected') },
            ]}
          />
        </Form.Item>
        {/* Hidden instead of removed, because removed fields would be missing in the request. */}
        <Form.Item name="allowed_user_ids" label={t('Users')} hidden={!restricted}>
          <Select
            mode="multiple"
            allowClear
            loading={users.loading}
            disabled={scoped || !users.data}
            showSearch={{ optionFilterProp: 'label' }}
            options={users.data?.map(({ id, username }) => ({ value: id, label: username }))}
          />
        </Form.Item>
        <Form.Item
          name="allowed_squad_ids"
          label={t('Squads')}
          hidden={!restricted}
          extra={t('It is enough to be selected or to be in a selected squad')}
        >
          <Select
            mode="multiple"
            allowClear
            loading={squads.loading}
            disabled={scoped || !squads.data}
            showSearch={{ optionFilterProp: 'label' }}
            options={squads.data?.map(({ id, name: label }) => ({ value: id, label }))}
          />
        </Form.Item>
        {restricted && scoped && (
          <Alert type="info" showIcon title={t('Only admins without a node limit can select users and squads')} />
        )}
        {restricted && userIds.length + squadIds.length === 0 && (
          <Alert type="warning" showIcon title={t('Nobody is selected, so nobody can connect')} style={{ marginTop: 8 }} />
        )}
      </Form>
    </Modal>
  );
}

export function AccessTag({ policy }: { policy: AccessPolicy }) {
  const { t } = useI18n();
  return policy.mode === 'allowlist' ? <Tag color="orange">{t('Only selected')}</Tag> : <Tag>{t('Everyone')}</Tag>;
}
