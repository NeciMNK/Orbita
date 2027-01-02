// Fields of the two kinds of relays in the connection wizard. The API refuses them for direct
// hosts, so the wizard mounts them for relays only, which also keeps them out of the submitted
// values. Transit relays have no DNS fields, because only allowlist relays swap their address.
import { Col, Divider, Form, Input, Row, Select } from 'antd';
import type { ClusterNode, Host } from '../api/client';
import { useI18n } from '../i18n';
import { isFQDN } from '../validation';

const MAX_STANDBY_DOMAINS = 10; // enforced by the API

interface RelayFieldsProps {
  hosts: Host[];
  nodes: ClusterNode[];
  /** Permanent transit relay instead of an allowlist relay. */
  transit: boolean;
}

/** Relay node, paired direct server ("decoy host" in the API), DNS references and standby domains. Use it inside of a form. */
export function RelayFields({ hosts, nodes, transit }: RelayFieldsProps) {
  const { t } = useI18n();
  // The API refuses a relay as decoy: it would send ordinary traffic through a relay.
  const decoyOptions = hosts
    .filter((host) => !host.is_whitelist_relay && !host.is_transit_relay)
    .map((host) => ({ value: host.id, label: `${host.name} (${host.domain})` }));

  return (
    <>
      <Divider titlePlacement="start">{t('Relay')}</Divider>
      <Row gutter={16}>
        <Col xs={24} sm={12}>
          <Form.Item
            name="relay_node_id"
            label={transit ? t('Relay node (optional)') : t('Relay node')}
            rules={[{ required: !transit, message: t('A relay needs a relay node') }]}
          >
            <Select
              allowClear={transit}
              options={nodes.map((node) => ({ value: node.id, label: node.name }))}
              showSearch={{ optionFilterProp: 'label' }}
            />
          </Form.Item>
        </Col>
        <Col xs={24} sm={12}>
          <Form.Item
            name="decoy_host_id"
            label={transit ? t('Target direct server (optional)') : t('Main direct server (while it is not blocked)')}
            extra={
              transit
                ? t('Users who pick this server go through the transit first, and directly only while the transit is down.')
                : t('Normal traffic goes directly through this server while it is reachable. It switches to relays only when the server is blocked, and returns afterwards.')
            }
          >
            <Select
              allowClear
              options={decoyOptions}
              placeholder={transit ? t('No target') : t('Automatic')}
              showSearch={{ optionFilterProp: 'label' }}
            />
          </Form.Item>
        </Col>
      </Row>
      {!transit && <AllowlistRelayFields />}
    </>
  );
}

/** What a blocked allowlist relay needs to move to another address or domain. */
function AllowlistRelayFields() {
  const { t } = useI18n();
  const form = Form.useFormInstance();
  const dnsRefRule = {
    pattern: /^[A-Za-z0-9._-]{0,128}$/,
    message: t('Use at most 128 letters, digits, ".", "_" and "-"'),
  };

  return (
    <>
      <Row gutter={16}>
        <Col xs={24} sm={8}>
          <Form.Item name="dns_provider" label={t('DNS provider')} rules={[dnsRefRule]}>
            <Input autoComplete="off" />
          </Form.Item>
        </Col>
        <Col xs={24} sm={8}>
          <Form.Item
            name="dns_zone_id"
            label={t('DNS zone ID')}
            extra={t('Required to swap the IP later')}
            rules={[dnsRefRule]}
          >
            <Input autoComplete="off" />
          </Form.Item>
        </Col>
        <Col xs={24} sm={8}>
          <Form.Item name="dns_record_id" label={t('DNS record ID')} rules={[dnsRefRule]}>
            <Input autoComplete="off" />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name="standby_domains"
        label={t('Standby domains')}
        extra={t('Replacements in case the domain itself gets blocked. Separate several with commas or spaces.')}
        // The rule compares with the main domain, so check again when that changes.
        dependencies={['domain']}
        rules={[
          {
            validator: async (_rule: unknown, domains: string[] | undefined) => {
              if (!domains) return;
              if (domains.length > MAX_STANDBY_DOMAINS) {
                throw new Error(t('Use at most {max} domains', { max: MAX_STANDBY_DOMAINS }));
              }
              const invalid = domains.find((domain) => !isFQDN(domain));
              if (invalid !== undefined) {
                throw new Error(t('"{value}" is not a full domain name', { value: invalid }));
              }
              const main = form.getFieldValue('domain') as string | undefined;
              const all = [main ?? '', ...domains].map((domain) => domain.toLowerCase());
              if (new Set(all).size !== all.length) {
                throw new Error(t('The domains must differ from the main domain and from each other'));
              }
            },
          },
        ]}
      >
        <Select mode="tags" open={false} tokenSeparators={[',', ' ', '\n']} placeholder="standby.example.com" />
      </Form.Item>
    </>
  );
}
