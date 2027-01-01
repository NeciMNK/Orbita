// Connection wizard: creates a host together with its inbound, in six tabs.
//
// Data flow: the driver schema of the chosen protocol decides which fields exist, and
// /tools/generate-keys supplies random ports, keys and paths. All values live in one form, of
// which only mounted fields are submitted: a tab must therefore mount exactly the fields that the
// API accepts for the current combination. The server validates everything again.
//
// Boundary: credentials of users are no part of an inbound. The panel adds them on its own.
import { ReloadOutlined } from '@ant-design/icons';
import {
  Alert,
  App,
  Button,
  Checkbox,
  Col,
  Collapse,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
  Segmented,
  Select,
  Space,
  Switch,
  Tabs,
  Tooltip,
  Typography,
} from 'antd';
import type { FormRule } from 'antd';
import { useCallback, useEffect, useRef, useState } from 'react';
import { createHost, errorMessage, generateKeys, getEdgeProxy } from '../api/client';
import type { ClusterNode, GeneratedKeys, Host, ProtocolDriverInfo, SNIScanResult } from '../api/client';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import {
  allowedValues,
  compactValue,
  deref,
  effectiveSchema,
  isRecord,
  previewValue,
  requiredDefaults,
  scalarError,
} from '../schema/jsonSchema';
import type { JsonSchema } from '../schema/jsonSchema';
import { isFQDN, isIPAddress, nameRules, textRule } from '../validation';
import { CodeBlock } from './CodeBlock';
import { PostQuantumFields } from './PostQuantumFields';
import { RealityTargetField } from './RealityTargetField';
import { RelayFields } from './RelayFields';
import { SchemaProperties } from './SchemaField';

// Limits and defaults of the API.
const MAX_PORT = 65_535;
const MAX_WEIGHT = 10_000;
const DEFAULT_WEIGHT = 100;
/** A relay should look like an ordinary web server from the outside. */
const RELAY_PORT = 443;
/** Where the installer puts a certificate on every server; used until the settings are loaded. */
const DEFAULT_CERT_FILE = '/etc/orbita/tls/fullchain.pem';
const DEFAULT_KEY_FILE = '/etc/orbita/tls/privkey.pem';

const SNIFFERS = ['http', 'tls', 'quic', 'fakedns'];

type TabKey = 'basic' | 'protocol' | 'stream' | 'security' | 'sniffing' | 'advanced';

/** What a single regenerate button replaces. */
type KeyPart = 'port' | 'secret' | 'path' | 'reality' | 'short_ids' | 'spider_x';

type FieldPath = (string | number)[];

interface WizardForm {
  name: string;
  domain: string;
  port: number;
  weight: number;
  enabled: boolean;
  is_whitelist_relay: boolean;
  // Mounted for relays only, hence undefined for direct hosts.
  relay_node_id?: string;
  decoy_host_id?: string;
  dns_provider?: string;
  dns_zone_id?: string;
  dns_record_id?: string;
  standby_domains?: string[];
  protocol: string;
  inbound_node_id?: string;
  /** The inbound document, shaped by the schema of the protocol. */
  inbound?: Record<string, unknown>;
}

/** Returns the tab that contains a field, to show the first mistake after a failed submit. */
function tabOf(path: FieldPath): TabKey {
  const [root, field, child] = path;
  if (root !== 'inbound' || field === 'tag' || field === 'listen_port') return 'basic';
  if (field === 'network' || field === 'transport_params') return 'stream';
  if (field === 'flow' || field === 'vless_decryption' || field === 'vless_encryption' || (field === 'settings' && child !== 'certificates')) return 'protocol';
  return field === 'sniffing' ? 'sniffing' : 'security';
}

/** The schema of a property, or undefined if the protocol has no such property. */
function propertyOf(schema: JsonSchema | undefined, root: JsonSchema | undefined, key: string): JsonSchema | undefined {
  const property = schema?.properties?.[key];
  return property && root && deref(property, root);
}

/** Schema without some of its properties, for those that have a field of their own. */
function without(schema: JsonSchema, keys: string[]): JsonSchema {
  return {
    ...schema,
    properties: Object.fromEntries(Object.entries(schema.properties ?? {}).filter(([key]) => !keys.includes(key))),
  };
}

/** The inbound of a protocol before its random values have arrived. */
function initialInbound(schema: JsonSchema): Record<string, unknown> {
  const inbound = requiredDefaults(schema, schema);
  for (const key of ['network', 'security']) {
    inbound[key] ??= propertyOf(schema, schema, key)?.default;
  }
  const settings = propertyOf(schema, schema, 'settings');
  if (settings?.required) inbound.settings = requiredDefaults(settings, schema);
  if (schema.properties?.sniffing) inbound.sniffing = { enabled: false, dest_override: ['http', 'tls', 'quic'] };
  return inbound;
}

/** Maps generated values to the fields of the protocol. Fields that it lacks are left out. */
function generatedFields(schema: JsonSchema, keys: GeneratedKeys, parts: KeyPart[]): [FieldPath, unknown][] {
  const fields: [FieldPath, unknown][] = [];
  if (parts.includes('port')) fields.push([['listen_port'], keys.port]);
  if (schema.properties?.reality_private_key) {
    if (parts.includes('reality')) {
      fields.push([['reality_private_key'], keys.private_key], [['reality_public_key'], keys.public_key]);
    }
    if (parts.includes('short_ids')) fields.push([['reality_short_ids'], keys.short_ids]);
    if (parts.includes('spider_x')) fields.push([['reality_spider_x'], keys.spider_x]);
    if (parts.includes('path')) fields.push([['transport_params', 'server', 'path'], keys.path]);
  } else if (parts.includes('secret')) {
    const settings = propertyOf(schema, schema, 'settings');
    const values: Record<string, unknown> = {
      method: keys.method,
      password: keys.password,
      secret: keys.secret,
      private_key: keys.private_key,
      ...keys.obfuscation,
    };
    for (const [key, value] of Object.entries(values)) {
      if (settings?.properties?.[key] && value !== undefined) fields.push([['settings', key], value]);
    }
  }
  return fields;
}

const ALL_PARTS: KeyPart[] = ['port', 'secret', 'path', 'reality', 'short_ids', 'spider_x'];
const REALITY_PARTS: KeyPart[] = ['reality', 'short_ids', 'spider_x'];

interface ConnectionWizardModalProps {
  hosts: Host[];
  nodes: ClusterNode[];
  /** Must not be empty. */
  drivers: ProtocolDriverInfo[];
  onClose: () => void;
  onCreated: () => void;
}

/** Dialog that creates a direct host or an allowlist relay. */
export function ConnectionWizardModal({ hosts, nodes, drivers, onClose, onCreated }: ConnectionWizardModalProps) {
  const { t, tx } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<WizardForm>();
  const edge = useApi(getEdgeProxy);
  const [tab, setTab] = useState<TabKey>('basic');
  const [saving, setSaving] = useState(false);
  const [generating, setGenerating] = useState(false);
  const [keyError, setKeyError] = useState<string | undefined>(undefined);
  /** Latest values, for those without a field, such as the public key of WireGuard. */
  const [keys, setKeys] = useState<GeneratedKeys | undefined>(undefined);
  const [sanDomains, setSanDomains] = useState<string[]>([]);
  // Numbers the requests for the current protocol. An answer for an earlier one is dropped, as it
  // would put the keys of another protocol into the form.
  const generation = useRef(0);
  // Values that the wizard derived itself. As long as a field still holds its derived value, the
  // admin has not touched it, and it keeps following its source.
  const derived = useRef<{ port?: number; tag?: string }>({});

  const defaultProtocol = (drivers.find((driver) => driver.id === 'vless') ?? drivers[0]).id;
  const protocol = Form.useWatch('protocol', form) ?? defaultProtocol;
  const isRelay = Form.useWatch('is_whitelist_relay', form) ?? false;
  const nodeId = Form.useWatch('inbound_node_id', form);
  // Mounted fields only, i.e. exactly what would be submitted.
  const watched = Form.useWatch('inbound', form);
  const schema = drivers.find((driver) => driver.id === protocol)?.settings_schema;
  const inbound: Record<string, unknown> = isRecord(watched) ? watched : schema ? initialInbound(schema) : {};
  const network = String(inbound.network ?? '');
  const security = String(inbound.security ?? '');

  // Has the conditional rules resolved, so that parts of it can be rendered separately.
  const effective = schema && effectiveSchema(schema, inbound, schema);
  const settingsSchema = propertyOf(effective, schema, 'settings');
  const transportSchema = propertyOf(effective, schema, 'transport_params');
  const hasXrayStream = schema?.properties?.reality_private_key !== undefined;
  const edgeActive = edge.data?.nodes.some((node) => node.node_id === nodeId && node.active) ?? false;

  // The dialog mounts the form after the first effects of this component have run. Until then the
  // form does not know its initial values.
  const currentProtocol = useCallback(
    () => (form.getFieldValue('protocol') as string | undefined) ?? defaultProtocol,
    [defaultProtocol, form],
  );

  const setInbound = useCallback(
    (path: FieldPath, value: unknown) => form.setFieldValue(['inbound', ...path] as never, value as never),
    [form],
  );

  /** Lets the public port and the tag follow the listen port, unless the admin changed them. */
  const followPort = useCallback(() => {
    const listenPort = form.getFieldValue(['inbound', 'listen_port']) as number | null | undefined;
    if (listenPort == null) return;
    const port = form.getFieldValue('is_whitelist_relay') ? RELAY_PORT : listenPort;
    const currentPort = form.getFieldValue('port') as number | null | undefined;
    if (currentPort == null || currentPort === derived.current.port) form.setFieldValue('port', port);
    const tag = `${currentProtocol()}-${listenPort}`;
    const currentTag = form.getFieldValue(['inbound', 'tag']) as string | undefined;
    if (!currentTag || currentTag === derived.current.tag) setInbound(['tag'], tag);
    derived.current = { port, tag };
  }, [currentProtocol, form, setInbound]);

  const regenerate = useCallback(
    async (parts: KeyPart[]) => {
      const id = currentProtocol();
      const driver = drivers.find((item) => item.id === id);
      if (!driver) return;
      const current = generation.current;
      setGenerating(true);
      setKeyError(undefined);
      try {
        // Decides about the key length of Shadowsocks; other protocols have no method.
        const method = form.getFieldValue(['inbound', 'settings', 'method']) as string | undefined;
        const fresh = await generateKeys({ protocol: id, method });
        if (current !== generation.current) return;
        setKeys((previous) => (parts.includes('secret') || !previous ? fresh : previous));
        for (const [path, value] of generatedFields(driver.settings_schema, fresh, parts)) {
          setInbound(path, value);
        }
        followPort();
      } catch (error) {
        if (current === generation.current) setKeyError(errorMessage(error));
      } finally {
        if (current === generation.current) setGenerating(false);
      }
    },
    [currentProtocol, drivers, form, followPort, setInbound],
  );

  // On open and for every protocol: start over with the defaults of the protocol.
  useEffect(() => {
    const driver = drivers.find((item) => item.id === protocol);
    if (!driver) return;
    generation.current++;
    // Replaces the whole object, so that nothing of the previous protocol stays behind.
    form.setFieldValue('inbound', initialInbound(driver.settings_schema));
    setKeys(undefined);
    void regenerate(ALL_PARTS);
    return () => {
      generation.current++;
    };
  }, [drivers, form, protocol, regenerate]);

  /** Fills in what the chosen security needs. */
  const enterSecurity = (next: string) => {
    if (next === 'reality') {
      void regenerate(REALITY_PARTS);
    } else if (next === 'tls' && hasXrayStream) {
      setInbound(['settings', 'certificates'], [
        {
          certificate_file: edge.data?.cert_file || DEFAULT_CERT_FILE,
          key_file: edge.data?.key_file || DEFAULT_KEY_FILE,
        },
      ]);
    }
  };

  // Network and security restrict each other. The later choice wins and corrects the other one,
  // because a disabled option would not tell the admin how to get there.
  const handleChange = (changed: Partial<WizardForm>) => {
    if (changed.is_whitelist_relay !== undefined) followPort();
    const change = changed.inbound;
    if (!change) return;
    if ('listen_port' in change) followPort();
    if (isRecord(change.settings) && 'method' in change.settings) void regenerate(['secret']);
    if (typeof change.network === 'string') {
      // XTLS Vision needs the raw TCP stream.
      if (change.network !== 'tcp' && change.network !== 'raw') setInbound(['flow'], undefined);
      if (change.network === 'ws' && security !== 'tls') {
        setInbound(['security'], 'tls');
        enterSecurity('tls');
        message.info(t('WebSocket works with TLS only, so the security was switched to TLS'));
      }
    }
    if (typeof change.security === 'string') {
      if (change.security === 'reality' && network === 'ws') {
        setInbound(['network'], 'tcp');
        message.info(t('Reality does not support WebSocket, so the network was switched to TCP'));
      }
      enterSecurity(change.security);
    }
  };

  const pickTarget = ({ target, san_domains }: SNIScanResult) => {
    setInbound(['reality_target'], target);
    setInbound(['sni_pool'], [target.replace(/:\d+$/, '')]);
    // Reality matches names exactly, so wildcards of the certificate are of no use.
    setSanDomains(san_domains.filter(isFQDN));
    void form.validateFields([['inbound', 'reality_target'], ['inbound', 'sni_pool']] as never).catch(() => undefined);
  };

  const submit = async (values: WizardForm) => {
    const document = compactValue(values.inbound);
    setSaving(true);
    try {
      const host = await createHost({
        name: values.name,
        domain: values.domain,
        port: values.port,
        weight: values.weight,
        enabled: values.enabled,
        is_whitelist_relay: values.is_whitelist_relay,
        relay_node_id: values.relay_node_id ?? null,
        decoy_host_id: values.decoy_host_id ?? null,
        dns_provider: values.dns_provider ?? '',
        dns_zone_id: values.dns_zone_id ?? '',
        dns_record_id: values.dns_record_id ?? '',
        standby_domains: values.standby_domains ?? [],
        inbound: {
          ...(isRecord(document) ? document : {}),
          protocol: values.protocol,
          node_id: values.inbound_node_id,
        },
      });
      message.success(t('Created {name}', { name: host.name }));
      onCreated();
    } catch (error) {
      message.error(errorMessage(error));
      setSaving(false);
    }
  };

  /** Checks a value, or each entry of a list, against the schema of an inbound property. */
  const schemaRule = (key: string, label: string): FormRule => ({
    validator: async (_rule: unknown, value: unknown) => {
      const property = propertyOf(effective, schema, key);
      if (!property || !schema) return;
      const empty = value == null || value === '' || (Array.isArray(value) && value.length === 0);
      if (empty) {
        if (effective?.required?.includes(key)) throw new Error(t('Required: {label}', { label }));
        return;
      }
      const checked = Array.isArray(value) ? deref(property.items ?? {}, schema) : property;
      for (const item of Array.isArray(value) ? value : [value]) {
        const problem = scalarError(checked, item, schema, t);
        if (problem) throw new Error(Array.isArray(value) ? `${String(item)}: ${problem}` : problem);
      }
    },
  });

  const regenerateButton = (parts: KeyPart[], label: string) => (
    <Tooltip title={t('Regenerate')}>
      <Button
        icon={<ReloadOutlined />}
        loading={generating}
        aria-label={t('Regenerate: {label}', { label })}
        onClick={() => void regenerate(parts)}
      />
    </Tooltip>
  );

  const basicTab = (
    <>
      <Row gutter={16}>
        <Col xs={12} sm={6}>
          <Form.Item name="enabled" label={t('Enabled')} valuePropName="checked">
            <Switch />
          </Form.Item>
        </Col>
        <Col xs={12} sm={18}>
          <Form.Item
            name="is_whitelist_relay"
            label={t('Allowlist relay')}
            valuePropName="checked"
            extra={t('A relay forwards TCP to an exit node and is used when direct hosts are unreachable')}
          >
            <Switch />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item name="name" label={t('Remark')} extra={t('Shown to users')} rules={nameRules(t, t('Remark'))}>
        <Input autoFocus autoComplete="off" />
      </Form.Item>
      <Row gutter={16}>
        <Col xs={24} sm={12}>
          <Form.Item
            name="inbound_node_id"
            label={isRelay ? t('Exit node of the relay') : t('Deploy on')}
            extra={t('Node that terminates the connection')}
          >
            <Select
              allowClear
              options={nodes.map((node) => ({ value: node.id, label: node.name }))}
              showSearch={{ optionFilterProp: 'label' }}
            />
          </Form.Item>
        </Col>
        <Col xs={24} sm={12}>
          <Form.Item
            name="protocol"
            label={t('Protocol')}
            rules={[{ required: true, message: t('Protocol is required') }]}
          >
            <Select options={drivers.map((driver) => ({ value: driver.id, label: tx(driver.display_name) }))} />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name="domain"
        label={t('Link address')}
        // Check again after toggling the relay switch, which changes the rule.
        dependencies={['is_whitelist_relay']}
        extra={
          isRelay
            ? t('Must be a domain name, never an IPv4 or IPv6 address: a blocked relay is replaced by a DNS update')
            : t('Domain name (recommended) or IP address')
        }
        rules={[
          { required: true, message: t('Domain is required') },
          isRelay
            ? textRule(isFQDN, t('Enter a full domain name such as relay.example.com, not an IP address'))
            : textRule((text) => isFQDN(text) || isIPAddress(text), t('Enter a full domain name or an IP address')),
        ]}
        normalize={(value: string) => value.trim()}
      >
        <Input autoComplete="off" placeholder={isRelay ? 'relay.example.com' : 'host.example.com'} />
      </Form.Item>
      <Row gutter={16}>
        <Col xs={24} sm={8}>
          <Form.Item label={t('Listen port')} required extra={t('On which the node listens')}>
            <Space.Compact style={{ width: '100%' }}>
              <Form.Item
                name={['inbound', 'listen_port']}
                noStyle
                rules={[{ required: true, message: t('Port is required') }]}
              >
                <InputNumber
                  min={1}
                  max={MAX_PORT}
                  precision={0}
                  style={{ width: '100%' }}
                  aria-label={t('Listen port')}
                />
              </Form.Item>
              {regenerateButton(['port'], t('Listen port'))}
            </Space.Compact>
          </Form.Item>
        </Col>
        <Col xs={24} sm={8}>
          <Form.Item
            name="port"
            label={t('Public port')}
            extra={t('To which clients connect. It follows the listen port until you change it.')}
            rules={[{ required: true, message: t('Port is required') }]}
          >
            <InputNumber min={1} max={MAX_PORT} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        </Col>
        <Col xs={24} sm={8}>
          <Form.Item
            name="weight"
            label={t('Order in subscriptions (weight)')}
            extra={t('A higher weight attracts more users')}
            rules={[{ required: true, message: t('Weight is required') }]}
          >
            <InputNumber min={1} max={MAX_WEIGHT} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        </Col>
      </Row>
      <Form.Item
        name={['inbound', 'tag']}
        label={t('Tag')}
        extra={t('Unique name of the inbound on the node')}
        rules={[{ required: true, whitespace: true, message: t('Required: {label}', { label: t('Tag') }) }]}
      >
        <Input autoComplete="off" />
      </Form.Item>
      {isRelay && <RelayFields hosts={hosts} nodes={nodes} />}
      <Alert
        type="info"
        showIcon
        title={
          edgeActive
            ? t('Nginx serves this node on 443 and 80')
            : t('The inbound listens on all addresses of the node. With the Edge Proxy active, Nginx takes over and subscriptions advertise port 443.')
        }
        description={
          <>
            {edgeActive && (
              <Typography.Paragraph>
                {t('Where the protocol allows it, the inbound listens on 127.0.0.1 only, and subscriptions advertise port 443 or 80 instead of the public port.')}
              </Typography.Paragraph>
            )}
            {t('Traffic limits, their monthly reset and expiry dates are set for each user, not for a connection.')}
          </>
        }
      />
    </>
  );

  // Shown only while it belongs to the private key in the form, which the admin may have replaced.
  const wireGuardKeys =
    settingsSchema?.properties?.private_key && isRecord(inbound.settings) && keys?.private_key === inbound.settings.private_key
      ? keys
      : undefined;
  const flowValues = allowedValues(propertyOf(effective, schema, 'flow') ?? {});

  const protocolTab = (
    <>
      {schema?.description && (
        <Typography.Paragraph type="secondary">{tx(schema.description)}</Typography.Paragraph>
      )}
      {hasXrayStream && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 24 }}
          title={t('Users connect with their own credentials')}
          description={t('The panel gives every user a UUID and puts it into the inbound and the subscription. There is no shared one to enter here.')}
        />
      )}
      {flowValues && (
        <Form.Item name={['inbound', 'flow']} label="Flow" rules={[schemaRule('flow', 'Flow')]}>
          <Select
            allowClear
            placeholder={t('(none)')}
            options={flowValues
              .filter((value) => typeof value === 'string' && value !== '')
              .map((value) => ({ value: value as string, label: value as string }))}
          />
        </Form.Item>
      )}
      {schema?.properties?.vless_encryption && (
        // Remount on a protocol change, which also discards the keys.
        <PostQuantumFields key={`vless-${protocol}`} kind="vless" inbound={inbound} rule={schemaRule} />
      )}
      {!hasXrayStream && settingsSchema && schema && (
        <>
          {(keys?.secret || keys?.private_key || settingsSchema.properties?.method) && (
            <Button
              icon={<ReloadOutlined />}
              loading={generating}
              style={{ marginBottom: 16 }}
              onClick={() => void regenerate(['secret'])}
            >
              {t('Generate new keys')}
            </Button>
          )}
          {settingsSchema.properties?.obfs_password && keys?.password && (
            <Button
              icon={<ReloadOutlined />}
              style={{ marginBottom: 16 }}
              // Not filled in by itself: obfuscation is a trade-off, see its description.
              onClick={() => setInbound(['settings', 'obfs_password'], keys.password)}
            >
              {t('Fill the obfuscation password with a random one')}
            </Button>
          )}
          {wireGuardKeys?.public_key && (
            <Form.Item label={t('Generated public key of the server')}>
              <Typography.Text code copyable>
                {wireGuardKeys.public_key}
              </Typography.Text>
            </Form.Item>
          )}
          {wireGuardKeys?.preshared_key && (
            <Form.Item
              label={t('Generated preshared key')}
              extra={t('For a static peer, if you add one below')}
            >
              <Typography.Text code copyable>
                {wireGuardKeys.preshared_key}
              </Typography.Text>
            </Form.Item>
          )}
          <SchemaProperties
            // Remount on a protocol change, so no field keeps the rules of the old schema.
            key={protocol}
            schema={settingsSchema}
            root={schema}
            path={['inbound', 'settings']}
            value={inbound.settings}
            required
          />
        </>
      )}
    </>
  );

  // The unconditional list: handleChange resolves conflicts with the security.
  const networks = allowedValues(propertyOf(schema, schema, 'network') ?? {}) ?? [];
  const serverSchema = propertyOf(transportSchema, schema, 'server');
  const clientSchema = propertyOf(transportSchema, schema, 'client');

  const streamTab = (
    <>
      <Form.Item
        name={['inbound', 'network']}
        label={t('Network')}
        extra={networks.length === 1 && t('This protocol has a fixed transport.')}
      >
        <Select
          disabled={networks.length < 2}
          options={networks.map((value) => ({ value: String(value), label: String(value) }))}
        />
      </Form.Item>
      {hasXrayStream && (network === 'ws' || network === 'xhttp') && (
        <>
          <Form.Item label={t('Path')} extra={t('A random path keeps scanners from finding the inbound')}>
            <Space.Compact style={{ width: '100%' }}>
              <Form.Item
                name={['inbound', 'transport_params', 'server', 'path']}
                noStyle
                rules={[{ pattern: /^\/[^\s?#]*$/, message: t('Must match {pattern}', { pattern: '/path' }) }]}
              >
                <Input autoComplete="off" aria-label={t('Path')} />
              </Form.Item>
              {regenerateButton(['path'], t('Path'))}
            </Space.Compact>
          </Form.Item>
          <Form.Item
            name={['inbound', 'transport_params', 'server', 'host']}
            label={t('Host header')}
            extra={t('Empty means the link address')}
            rules={[textRule(isFQDN, t('Enter a full domain name'))]}
            normalize={(value: string) => value.trim() || undefined}
          >
            <Input autoComplete="off" />
          </Form.Item>
        </>
      )}
      {network === 'xhttp' && schema && serverSchema && clientSchema && (
        <Collapse
          items={[
            {
              key: 'more',
              label: t('More transport settings'),
              forceRender: true,
              children: (
                <SchemaProperties
                  schema={{
                    type: 'object',
                    properties: {
                      server: without(serverSchema, ['host', 'path']),
                      // xmux may be given in two places, of which one is enough.
                      client: without(clientSchema, ['extra']),
                    },
                  }}
                  root={schema}
                  path={['inbound', 'transport_params']}
                  value={inbound.transport_params}
                  required={false}
                />
              ),
            },
          ]}
        />
      )}
    </>
  );

  const securities = allowedValues(propertyOf(schema, schema, 'security') ?? {}) ?? [];
  const fingerprints = allowedValues(propertyOf(schema, schema, 'reality_fingerprint') ?? {}) ?? [];

  const securityTab = (
    <>
      <Form.Item name={['inbound', 'security']} label={t('Security')}>
        <Segmented
          options={[
            { value: 'none', label: t('None') },
            { value: 'tls', label: 'TLS' },
            { value: 'reality', label: 'Reality' },
          ].map((option) => ({
            ...option,
            disabled: !securities.includes(option.value),
            tooltip: securities.includes(option.value) ? undefined : t('Not supported by this protocol'),
          }))}
        />
      </Form.Item>
      {!hasXrayStream && (
        <Alert
          type="info"
          showIcon
          title={
            security === 'tls'
              ? t('This protocol always uses TLS. Its certificate files are on the Protocol tab.')
              : t('This protocol has no TLS or Reality layer.')
          }
        />
      )}
      {hasXrayStream && security === 'tls' && schema && settingsSchema && (
        <SchemaProperties
          schema={settingsSchema}
          root={schema}
          path={['inbound', 'settings']}
          value={inbound.settings}
          required
        />
      )}
      {hasXrayStream && security === 'reality' && (
        <>
          <Row gutter={16}>
            <Col xs={24} sm={12}>
              <Form.Item name={['inbound', 'reality_fingerprint']} label={t('uTLS fingerprint')}>
                <Select
                  allowClear
                  placeholder={t('Default: {value}', {
                    value: String(propertyOf(schema, schema, 'reality_fingerprint')?.default ?? ''),
                  })}
                  options={fingerprints
                    .filter((value) => value !== '')
                    .map((value) => ({ value: String(value), label: String(value) }))}
                />
              </Form.Item>
            </Col>
            <Col xs={24} sm={12}>
              <Form.Item name={['inbound', 'reality_xver']} label={t('Xver (PROXY protocol)')}>
                <Select placeholder="0" options={[0, 1, 2].map((value) => ({ value, label: String(value) }))} />
              </Form.Item>
            </Col>
          </Row>
          <RealityTargetField
            name={['inbound', 'reality_target']}
            rules={[
              { required: true, message: t('Required: {label}', { label: t('Target') }) },
              { pattern: /^\S+:\d{1,5}$/, message: t('Must match {pattern}', { pattern: 'host:port' }) },
            ]}
            target={typeof inbound.reality_target === 'string' ? inbound.reality_target : ''}
            onPick={pickTarget}
          />
        </>
      )}
      {hasXrayStream && network !== 'ws' && (
        <Form.Item
          name={['inbound', 'sni_pool']}
          label="SNI"
          required={security === 'reality'}
          extra={t('Exact server names without wildcards')}
          rules={[schemaRule('sni_pool', 'SNI')]}
        >
          <Select
            mode="tags"
            tokenSeparators={[',', ' ', '\n']}
            options={sanDomains.map((value) => ({ value, label: value }))}
            placeholder="www.example.com"
          />
        </Form.Item>
      )}
      {hasXrayStream && security === 'reality' && (
        <>
          <Form.Item label={t('Short IDs')} required extra={t('Even number of hexadecimal digits, at most 16')}>
            <Flex gap="small">
              <Form.Item
                name={['inbound', 'reality_short_ids']}
                noStyle
                rules={[schemaRule('reality_short_ids', t('Short IDs'))]}
              >
                <Select mode="tags" open={false} tokenSeparators={[',', ' ', '\n']} aria-label={t('Short IDs')} />
              </Form.Item>
              {regenerateButton(['short_ids'], t('Short IDs'))}
            </Flex>
          </Form.Item>
          <Form.Item label="SpiderX" extra={tx('First path that clients request from the camouflage site')}>
            <Space.Compact style={{ width: '100%' }}>
              <Form.Item
                name={['inbound', 'reality_spider_x']}
                noStyle
                rules={[schemaRule('reality_spider_x', 'SpiderX')]}
                normalize={(value: string) => value.trim() || undefined}
              >
                <Input autoComplete="off" aria-label="SpiderX" />
              </Form.Item>
              {regenerateButton(['spider_x'], 'SpiderX')}
            </Space.Compact>
          </Form.Item>
          <Form.Item
            name={['inbound', 'reality_public_key']}
            label={t('Public key')}
            required
            rules={[schemaRule('reality_public_key', t('Public key'))]}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item label={t('Private key')} required>
            <Space.Compact style={{ width: '100%' }}>
              <Form.Item
                name={['inbound', 'reality_private_key']}
                noStyle
                rules={[schemaRule('reality_private_key', t('Private key'))]}
              >
                <Input.Password autoComplete="new-password" aria-label={t('Private key')} />
              </Form.Item>
              {/* Always both keys: the server refuses a pair that does not match. */}
              {regenerateButton(['reality'], t('Private key'))}
            </Space.Compact>
          </Form.Item>
          <PostQuantumFields key={`reality-${protocol}`} kind="reality" inbound={inbound} rule={schemaRule} />
        </>
      )}
    </>
  );

  const sniffingTab = schema?.properties?.sniffing ? (
    <>
      <Form.Item
        name={['inbound', 'sniffing', 'enabled']}
        label={t('Recover the destination domain from the traffic')}
        valuePropName="checked"
        extra={t('Routing by domain needs it for clients that send only IP addresses')}
      >
        <Switch />
      </Form.Item>
      <Form.Item name={['inbound', 'sniffing', 'dest_override']} label={t('Look for domains in')}>
        <Checkbox.Group options={SNIFFERS} />
      </Form.Item>
    </>
  ) : (
    <Alert type="info" showIcon title={t('Not supported by this protocol')} />
  );

  const preview = schema && {
    protocol,
    node_id: nodeId,
    ...(previewValue(schema, compactValue(inbound), schema) as Record<string, unknown> | undefined),
  };

  // forceRender: a tab that was never opened must still validate and submit its fields.
  const tabs = [
    { key: 'basic', label: t('Basic'), children: basicTab, forceRender: true },
    { key: 'protocol', label: t('Protocol'), children: protocolTab, forceRender: true },
    { key: 'stream', label: t('Stream'), children: streamTab, forceRender: true },
    { key: 'security', label: t('Security'), children: securityTab, forceRender: true },
    { key: 'sniffing', label: t('Sniffing'), children: sniffingTab, forceRender: true },
    {
      key: 'advanced',
      label: t('Advanced template'),
      children: (
        <>
          <Typography.Paragraph type="secondary">
            {t('What will be sent to the panel. Secrets are masked.')}
          </Typography.Paragraph>
          <CodeBlock title={t('Inbound')} text={JSON.stringify(preview ?? {}, null, 2)} />
        </>
      ),
    },
  ];

  return (
    <Modal
      open
      title={t('Create connection')}
      okText={t('Create')}
      width={860}
      confirmLoading={saving}
      onOk={() => form.submit()}
      onCancel={onClose}
      // A stray click must not discard a long form.
      maskClosable={false}
    >
      {keyError !== undefined && (
        <Alert type="warning" showIcon title={t('Random values could not be generated')} description={keyError} />
      )}
      <Form<WizardForm>
        form={form}
        layout="vertical"
        initialValues={{
          weight: DEFAULT_WEIGHT,
          enabled: true,
          is_whitelist_relay: false,
          protocol: defaultProtocol,
        }}
        onValuesChange={handleChange}
        onFinish={(values) => void submit(values)}
        onFinishFailed={({ errorFields }) => {
          if (errorFields[0]) setTab(tabOf(errorFields[0].name as FieldPath));
        }}
      >
        <Tabs activeKey={tab} onChange={(key) => setTab(key as TabKey)} items={tabs} />
      </Form>
    </Modal>
  );
}
