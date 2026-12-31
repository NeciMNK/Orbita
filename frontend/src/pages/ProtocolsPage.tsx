import { App, Button, Card, Col, Empty, Flex, Form, Row, Spin, Tabs, Tag, Typography } from 'antd';
import { useMemo } from 'react';
import { listProtocols } from '../api/client';
import type { ProtocolDriverInfo } from '../api/client';
import { LoadError } from '../components/LoadError';
import { SchemaProperties } from '../components/SchemaField';
import { useApi } from '../hooks/useApi';
import { useI18n } from '../i18n';
import { previewValue, requiredDefaults } from '../schema/jsonSchema';

function DriverForm({ driver }: { driver: ProtocolDriverInfo }) {
  const { t, tx } = useI18n();
  const { message } = App.useApp();
  const schema = driver.settings_schema;
  const initialValues = useMemo(() => requiredDefaults(schema, schema), [schema]);
  const [form] = Form.useForm();
  const watched: unknown = Form.useWatch([], form);
  const values = watched ?? initialValues;

  const validate = async () => {
    try {
      await form.validateFields();
      message.success(t('No problems found'));
    } catch {
      message.error(t('Some settings are missing or invalid'));
    }
  };

  return (
    <Row gutter={[16, 16]}>
      <Col xs={24} xl={14}>
        <Card
          title={tx(schema.title ?? driver.display_name)}
          extra={<Tag>{driver.runtime_kind}</Tag>}
        >
          <Form
            form={form}
            name={`driver-${driver.id}`}
            layout="vertical"
            initialValues={initialValues}
            scrollToFirstError
          >
            <SchemaProperties schema={schema} root={schema} path={[]} value={values} required />
            <Flex gap="small">
              <Button type="primary" onClick={() => void validate()}>
                {t('Check settings')}
              </Button>
              <Button onClick={() => form.resetFields()}>{t('Reset')}</Button>
            </Flex>
          </Form>
        </Card>
      </Col>
      <Col xs={24} xl={10}>
        <Card title={t('Configuration preview')}>
          <Typography.Paragraph type="secondary">
            {t('Nothing is saved. Secrets are masked, and the server may apply further checks.')}
          </Typography.Paragraph>
          <pre style={{ margin: 0, overflowX: 'auto' }}>
            {JSON.stringify(previewValue(schema, values, schema) ?? {}, null, 2)}
          </pre>
        </Card>
      </Col>
    </Row>
  );
}

export function ProtocolsPage() {
  const { t, tx } = useI18n();
  const protocols = useApi(listProtocols);
  const drivers = protocols.data ?? [];

  return (
    <Flex vertical gap="middle">
      <LoadError what={t('protocol drivers')} error={protocols.error} onRetry={protocols.reload} />
      {protocols.loading && <Spin />}
      {protocols.data && drivers.length === 0 && (
        <Empty description={t('No protocol drivers are registered')} />
      )}
      {drivers.length > 0 && (
        <Tabs
          items={drivers.map((driver) => ({
            key: driver.id,
            label: tx(driver.display_name),
            children: <DriverForm driver={driver} />,
          }))}
        />
      )}
    </Flex>
  );
}
