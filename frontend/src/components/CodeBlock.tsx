// Read-only text such as a config file, with a copy button.
import { Typography } from 'antd';
import { useI18n } from '../i18n';

interface CodeBlockProps {
  title: string;
  text: string;
}

/** Shows preformatted text that scrolls instead of stretching the page. */
export function CodeBlock({ title, text }: CodeBlockProps) {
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
        }}
      >
        {text}
      </pre>
    </div>
  );
}
