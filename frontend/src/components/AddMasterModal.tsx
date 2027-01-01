// Dialog that adds a master panel to the cluster.
//
// Data flow: the form registers the master, and the API answers with a shell command that contains
// a one-time token. The dialog shows the command until it is closed; afterwards nobody can read it
// again. The master appears as healthy once its server has run the command.
import { Alert, App, Button, Flex, Form, Input, InputNumber, Modal, Radio, Typography } from 'antd';
import { useState } from 'react';
import { createMaster, errorMessage } from '../api/client';
import type { CreatedMaster, CreateMasterRequest, MasterNode } from '../api/client';
import { useI18n } from '../i18n';
import { textRule } from '../validation';
import { CodeBlock } from './CodeBlock';

/** Limit of the API. */
export const MAX_PRIORITY = 10_000;
const PRIORITY_STEP = 10; // leaves room for masters in between

// The same as in the API: the name becomes part of a shell command.
const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;
// Only catches typing mistakes such as a URL; the API checks the address completely.
const ADDRESS_PATTERN = /^[A-Za-z0-9[][A-Za-z0-9.:[\]-]*$/;

interface MasterForm {
  name: string;
  address?: string;
  role: CreateMasterRequest['role'];
  /** Hidden for a witness. */
  priority?: number;
}

interface AddMasterModalProps {
  /** The current masters, for a suggestion of the priority. */
  masters: MasterNode[];
  /** Called as soon as the master is registered, while the command is still on screen. */
  onCreated: () => void;
  onClose: () => void;
}

export function AddMasterModal({ masters, onCreated, onClose }: AddMasterModalProps) {
  const { t, locale } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<MasterForm>();
  const [saving, setSaving] = useState(false);
  const [created, setCreated] = useState<CreatedMaster | null>(null);
  const witness = Form.useWatch('role', form) === 'witness';

  // Behind all others, so that the new master does not take over by surprise.
  const ranks = masters.filter(({ role }) => role !== 'witness').map(({ priority }) => priority);
  const lastRank = Math.min(Math.max(0, ...ranks) + PRIORITY_STEP, MAX_PRIORITY);

  const submit = async (values: MasterForm) => {
    setSaving(true);
    try {
      const result = await createMaster({
        name: values.name,
        address: values.address ?? '',
        role: values.role,
        priority: values.priority ?? lastRank,
      });
      setCreated(result);
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  if (created) {
    return (
      <Modal
        open
        title={t('Run this command on the new server')}
        width={720}
        footer={
          <Button type="primary" onClick={onClose}>
            {t('Done')}
          </Button>
        }
        onCancel={onClose}
        // A stray click must not discard the token, which cannot be shown again.
        maskClosable={false}
      >
        <Flex vertical gap="middle">
          <Typography.Text>
            {created.master.role === 'witness'
              ? t('It installs the witness on a Linux server with systemd and connects it to the cluster. The table then shows it as healthy.')
              : t('It installs Orbita on a Linux server with systemd, copies the current state of this panel and connects it to the cluster. The table then shows it as healthy.')}
          </Typography.Text>
          <CodeBlock title={t('Install and sync command')} text={created.install_command} wrap />
          <Alert
            type="warning"
            showIcon
            title={t('The command contains a secret token')}
            description={t('It works once, until {time}, and is not shown again.', {
              time: new Date(created.expires_at).toLocaleString(locale),
            })}
          />
        </Flex>
      </Modal>
    );
  }

  return (
    <Modal
      open
      title={t('Add master panel')}
      okText={t('Generate command')}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
    >
      <Form<MasterForm>
        form={form}
        layout="vertical"
        initialValues={{ role: 'standby', priority: lastRank }}
        onFinish={(values) => void submit(values)}
      >
        <Form.Item
          name="name"
          label={t('Name')}
          rules={[
            { required: true, message: t('Name is required') },
            textRule((text) => NAME_PATTERN.test(text), t('Use up to 63 letters, digits, dots, dashes or underscores')),
          ]}
        >
          <Input autoFocus autoComplete="off" placeholder="master-2" />
        </Form.Item>
        <Form.Item
          name="address"
          label={t('Address')}
          extra={t('Public address for nodes, optionally with a port. If empty, the installer uses the local address of the server.')}
          normalize={(value: string) => value.trim()}
          rules={[
            textRule((text) => ADDRESS_PATTERN.test(text), t('Enter a domain or an IP address, optionally with a port')),
          ]}
        >
          <Input autoComplete="off" placeholder="m2.example.com" />
        </Form.Item>
        <Form.Item
          name="role"
          label={t('Role')}
          extra={t('A standby has a copy of the panel and can take over. A witness only reports that it is alive and never leads.')}
        >
          <Radio.Group
            optionType="button"
            options={[
              { value: 'standby', label: t('STANDBY') },
              { value: 'witness', label: t('WITNESS') },
            ]}
          />
        </Form.Item>
        {!witness && (
          <Form.Item
            name="priority"
            label={t('Priority')}
            extra={t('The lowest number is preferred')}
            rules={[{ required: true, message: t('Priority is required') }]}
          >
            <InputNumber min={0} max={MAX_PRIORITY} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        )}
      </Form>
    </Modal>
  );
}
