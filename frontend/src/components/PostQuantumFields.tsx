// Post-quantum part of the connection wizard: a switch that reveals a server and a client key with
// a button that generates both.
//
// Data flow: the values live in the form of the wizard, under "inbound". Only mounted fields are
// submitted, so switching off is enough to leave the keys out. /tools/generate-keys supplies pairs;
// the server checks again that they belong together.
import { KeyOutlined } from '@ant-design/icons';
import { App, Button, Card, Flex, Form, Input, Segmented, Switch, Typography } from 'antd';
import type { FormRule } from 'antd';
import { useEffect, useRef, useState } from 'react';
import { errorMessage, generatePQKeys } from '../api/client';
import type { GeneratePQKeysRequest, VLESSRTT } from '../api/client';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

interface Kind {
  title: MessageKey;
  hint: MessageKey;
  button: MessageKey;
  secret: { field: string; label: MessageKey };
  shared: { field: string; label: MessageKey; extra?: MessageKey; required: boolean };
}

const KINDS: Record<'vless' | 'reality', Kind> = {
  vless: {
    title: 'VLESS encryption (ML-KEM-768)',
    hint: 'Protects recorded traffic from future quantum computers. Needs a recent Xray or Mihomo; Sing-box subscriptions leave this connection out.',
    button: 'Generate ML-KEM-768',
    secret: { field: 'vless_decryption', label: 'Decryption (server)' },
    shared: { field: 'vless_encryption', label: 'Encryption (client)', required: true },
  },
  reality: {
    title: 'Reality signature (ML-DSA-65)',
    hint: 'Adds a post-quantum signature to the Reality handshake. The certificate of the target must be longer than 3500 bytes.',
    button: 'Generate ML-DSA-65',
    secret: { field: 'reality_mldsa65_seed', label: 'Seed (server)' },
    shared: {
      field: 'reality_mldsa65_verify',
      label: 'Verify key (client, pqv)',
      extra: 'Optional. With it, clients refuse a server without a valid signature.',
      required: false,
    },
  },
};

/** Position of the RTT mode in the client string, method.mode.rtt.key. */
const RTT_PART = 2;

interface PostQuantumFieldsProps {
  kind: keyof typeof KINDS;
  /** Current inbound of the form. */
  inbound: Record<string, unknown>;
  /** Returns the rule that checks a field against the schema of the protocol. */
  rule: (field: string, label: string) => FormRule;
}

/** Must be used inside of the form of the wizard. */
export function PostQuantumFields({ kind, inbound, rule }: PostQuantumFieldsProps) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const form = Form.useFormInstance();
  const [enabled, setEnabled] = useState(false);
  const [generating, setGenerating] = useState(false);
  const [rtt, setRTT] = useState<VLESSRTT>('0rtt');
  // An answer that arrives after a protocol change must not write into the new inbound.
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const { title, hint, button, secret, shared } = KINDS[kind];

  const generate = async () => {
    const request: GeneratePQKeysRequest = kind === 'vless' ? { type: 'vless_pq', rtt } : { type: 'mldsa65' };
    setGenerating(true);
    try {
      const keys = await generatePQKeys(request);
      if (!mounted.current) return;
      const values = { ...keys } as Record<string, unknown>;
      for (const { field } of [secret, shared]) form.setFieldValue(['inbound', field], values[field]);
      // Removes the errors of the previous values. New ones appear below the fields by themselves.
      void form.validateFields([secret, shared].map(({ field }) => ['inbound', field])).catch(() => undefined);
    } catch (error) {
      if (mounted.current) message.error(errorMessage(error));
    } finally {
      if (mounted.current) setGenerating(false);
    }
  };

  const toggle = (on: boolean) => {
    setEnabled(on);
    // Keep keys from before: the admin may have pasted them.
    if (on && !form.getFieldValue(['inbound', secret.field])) void generate();
  };

  const clientText = inbound[shared.field];
  const clientParts = typeof clientText === 'string' ? clientText.split('.') : [];
  const written = clientParts[RTT_PART];
  // A pasted string decides itself.
  const currentRTT = written === '0rtt' || written === '1rtt' ? written : rtt;

  const changeRTT = (next: VLESSRTT) => {
    setRTT(next);
    // The mode is no part of the key pair, so the keys can stay.
    if (written === '0rtt' || written === '1rtt') {
      const text = clientParts.map((part, index) => (index === RTT_PART ? next : part)).join('.');
      form.setFieldValue(['inbound', shared.field], text);
    }
  };

  const trim = (value: string) => value.trim() || undefined;

  return (
    <Card
      size="small"
      title={`${t('Post-quantum encryption')}: ${t(title)}`}
      extra={<Switch checked={enabled} onChange={toggle} aria-label={t(title)} />}
      style={{ marginBottom: 24 }}
      // Without this, the card would show an empty body while the switch is off.
      styles={{ body: enabled ? undefined : { display: 'none' } }}
    >
      {enabled && (
        <>
          <Typography.Paragraph type="secondary">{t(hint)}</Typography.Paragraph>
          {kind === 'vless' && (
            <Form.Item
              label={t('Session resumption')}
              extra={t('Affects only the client string. 0-RTT reconnects faster.')}
            >
              <Segmented<VLESSRTT>
                aria-label={t('Session resumption')}
                value={currentRTT}
                onChange={changeRTT}
                options={[
                  { value: '0rtt', label: t('0-RTT (600s ticket)') },
                  { value: '1rtt', label: t('1-RTT (always a full handshake)') },
                ]}
              />
            </Form.Item>
          )}
          <Flex style={{ marginBottom: 16 }}>
            <Button icon={<KeyOutlined />} loading={generating} onClick={() => void generate()}>
              {t(button)}
            </Button>
          </Flex>
          <Form.Item
            name={['inbound', secret.field]}
            label={t(secret.label)}
            normalize={trim}
            rules={[
              { required: true, message: t('Required: {label}', { label: t(secret.label) }) },
              rule(secret.field, t(secret.label)),
            ]}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item
            name={['inbound', shared.field]}
            label={t(shared.label)}
            extra={shared.extra && t(shared.extra)}
            normalize={trim}
            rules={[
              { required: shared.required, message: t('Required: {label}', { label: t(shared.label) }) },
              rule(shared.field, t(shared.label)),
            ]}
          >
            <Input autoComplete="off" />
          </Form.Item>
        </>
      )}
    </Card>
  );
}
