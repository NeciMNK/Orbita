import { DeleteOutlined, PlusOutlined } from '@ant-design/icons';
import { Button, Card, Checkbox, Flex, Form, Input, InputNumber, Select, Switch, Typography } from 'antd';
import type { ReactElement } from 'react';
import {
  allowedValues,
  deref,
  effectiveSchema,
  isRecord,
  requiredDefaults,
  scalarError,
} from '../schema/jsonSchema';
import type { JsonSchema } from '../schema/jsonSchema';
import { useI18n } from '../i18n';
import type { I18n } from '../i18n';

type FieldPath = (string | number)[];

const MAX_DEPTH = 8; // stops recursive schemas

interface SchemaPropertiesProps {
  schema: JsonSchema;
  root: JsonSchema;
  /** Form path of the object, relative to the closest enclosing list. */
  path: FieldPath;
  /** Current value of the object, used to evaluate conditional rules. */
  value: unknown;
  /** Whether the object must exist, so that its required properties apply. */
  required: boolean;
  depth?: number;
}

/** Renders one form field per property of an object schema. */
export function SchemaProperties(props: SchemaPropertiesProps) {
  const { t, tx } = useI18n();
  const { root, path, value, required, depth = 0 } = props;
  const schema = effectiveSchema(props.schema, value, root);
  if (depth > MAX_DEPTH) {
    return <Typography.Text type="secondary">{t('Nested too deeply to display')}</Typography.Text>;
  }
  return (
    <>
      {Object.entries(schema.properties ?? {}).map(([key, property]) => (
        <SchemaField
          key={key}
          schema={property}
          root={root}
          path={[...path, key]}
          label={tx(deref(property, root).title ?? key)}
          value={isRecord(value) ? value[key] : undefined}
          required={required && (schema.required ?? []).includes(key)}
          depth={depth}
        />
      ))}
    </>
  );
}

interface SchemaFieldProps {
  schema: JsonSchema;
  root: JsonSchema;
  path: FieldPath;
  label: string;
  value: unknown;
  required: boolean;
  depth: number;
}

function SchemaField({ root, path, label, value, required, depth, ...props }: SchemaFieldProps) {
  const { t, tx } = useI18n();
  const schema = deref(props.schema, root);

  if (schema.type === 'object') {
    return (
      <Card size="small" title={label} style={{ marginBottom: 24 }}>
        <SchemaProperties
          schema={schema}
          root={root}
          path={path}
          value={value}
          required={required}
          depth={depth + 1}
        />
      </Card>
    );
  }
  if (schema.type === 'array') {
    return (
      <ArrayField
        schema={schema}
        root={root}
        path={path}
        label={label}
        value={value}
        required={required}
        depth={depth}
      />
    );
  }
  if (schema.type === 'boolean') {
    return (
      <Form.Item name={path} label={label} extra={schema.description && tx(schema.description)} valuePropName="checked">
        <Switch />
      </Form.Item>
    );
  }
  return (
    <Form.Item
      name={path}
      label={label}
      extra={schema.description && tx(schema.description)}
      required={required}
      normalize={(input: unknown) => normalizeInput(schema, input, root)}
      rules={[
        {
          validator: async (_rule: unknown, input: unknown) => {
            if (input == null) {
              if (required) throw new Error(t('Required: {label}', { label }));
              return;
            }
            const problem = scalarError(schema, input, root, t);
            if (problem) throw new Error(problem);
          },
        },
      ]}
    >
      {scalarControl(schema, required, t)}
    </Form.Item>
  );
}

function ArrayField({ schema, root, path, label, value, required, depth }: SchemaFieldProps) {
  const { t, tx } = useI18n();
  const items = deref(schema.items ?? {}, root);
  const minItems = schema.minItems ?? 0;
  const maxItems = schema.maxItems ?? Infinity;
  const emptyItem = items.type === 'object' ? requiredDefaults(items, root) : '';

  // A closed set of texts is a choice of several, so checkboxes serve better than a growing list.
  // They cannot express limits on the number of entries.
  const choices = allowedValues(items)?.filter((item) => typeof item === 'string');
  if (choices && schema.minItems === undefined && schema.maxItems === undefined) {
    return (
      <Form.Item name={path} label={label} extra={schema.description && tx(schema.description)} required={required}>
        <Checkbox.Group options={choices} />
      </Form.Item>
    );
  }

  return (
    <Form.Item label={label} extra={schema.description && tx(schema.description)} required={required && minItems > 0}>
      <Form.List
        name={path}
        rules={[
          {
            validator: async (_rule: unknown, entries: unknown) => {
              const count = Array.isArray(entries) ? entries.length : 0;
              if ((required || count > 0) && count < minItems) {
                throw new Error(t('Add at least {min}', { min: minItems }));
              }
              if (count > maxItems) {
                throw new Error(
                  maxItems === 0
                    ? t('Must be empty in combination with the other settings')
                    : t('Remove entries until at most {max} are left', { max: maxItems }),
                );
              }
            },
          },
        ]}
      >
        {(fields, { add, remove }, { errors }) => (
          <Flex vertical gap="small">
            {fields.map((field) => (
              <Flex key={field.key} gap="small" align="start">
                <div style={{ flex: 1 }}>
                  {items.type === 'object' ? (
                    <Card size="small">
                      <SchemaProperties
                        schema={items}
                        root={root}
                        path={[field.name]}
                        value={Array.isArray(value) ? value[field.name] : undefined}
                        required
                        depth={depth + 1}
                      />
                    </Card>
                  ) : (
                    <Form.Item
                      name={field.name}
                      style={{ marginBottom: 0 }}
                      rules={[
                        {
                          validator: async (_rule: unknown, input: unknown) => {
                            const problem = scalarError(items, input ?? '', root, t);
                            if (problem) throw new Error(problem);
                          },
                        },
                      ]}
                    >
                      {scalarControl(items, true, t)}
                    </Form.Item>
                  )}
                </div>
                <Button
                  aria-label={t('Remove entry from {label}', { label })}
                  icon={<DeleteOutlined />}
                  onClick={() => remove(field.name)}
                />
              </Flex>
            ))}
            <Button
              type="dashed"
              icon={<PlusOutlined />}
              disabled={fields.length >= maxItems}
              onClick={() => add(emptyItem)}
            >
              {t('Add')}
            </Button>
            <Form.ErrorList errors={errors} />
          </Flex>
        )}
      </Form.List>
    </Form.Item>
  );
}

/** Clearing a text field unsets it; digits become numbers where both are allowed. */
function normalizeInput(schema: JsonSchema, input: unknown, root: JsonSchema): unknown {
  if (input === '' && !allowedValues(schema)) return undefined;
  const acceptsInteger = schema.oneOf?.some((option) => deref(option, root).type === 'integer');
  if (acceptsInteger && typeof input === 'string' && /^\d{1,15}$/.test(input)) {
    return Number(input);
  }
  return input;
}

function scalarControl(schema: JsonSchema, required: boolean, t: I18n['t']): ReactElement {
  const placeholder =
    schema.default === undefined || schema.default === ''
      ? undefined
      : t('Default: {value}', { value: String(schema.default) });

  const allowed = allowedValues(schema);
  if (allowed) {
    const options = allowed
      .filter((value) => typeof value === 'string' || typeof value === 'number')
      .map((value) => ({ value, label: value === '' ? t('(none)') : String(value) }));
    return <Select options={options} allowClear={!required} placeholder={placeholder} />;
  }
  if (schema.type === 'integer' || schema.type === 'number') {
    return (
      <InputNumber
        precision={schema.type === 'integer' ? 0 : undefined}
        placeholder={placeholder}
        style={{ width: '100%' }}
      />
    );
  }
  if (schema.writeOnly) {
    return <Input.Password autoComplete="new-password" placeholder={placeholder} />;
  }
  return <Input autoComplete="off" placeholder={placeholder} />;
}
