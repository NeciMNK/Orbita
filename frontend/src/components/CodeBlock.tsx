// Read-only text such as a config file, with a copy button.
import { Typography } from 'antd';
import { useI18n } from '../i18n';

interface CodeBlockProps {
  title: string;
  text: string;
  /** Breaks long lines, for a command that is a single one. */
  wrap?: boolean;
}

/** Shows preformatted text that scrolls instead of stretching the page. */
export function CodeBlock({ title, text, wrap = false }: CodeBlockProps) {
  const { t } = useI18n();
  return (
    <div>
      <Typography.Text strong copyable={{ text, tooltips: [t('Copy'), t('Copied')] }}>
        {title}
      </Typography.Text>
      {/* Focusable, because keyboard users could not scroll it otherwise. */}
      <pre
        tabIndex={0}
        aria-label={title}
        style={{
          margin: '8px 0 0',
          padding: 12,
          maxHeight: 420,
          overflow: 'auto',
          borderRadius: 6,
          background: 'rgba(0, 0, 0, 0.3)',
          fontSize: 12,
          ...(wrap && { whiteSpace: 'pre-wrap', wordBreak: 'break-all' }),
        }}
      >
        {text}
      </pre>
    </div>
  );
}
