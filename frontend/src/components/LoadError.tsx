import { Alert, Button } from 'antd';
import { useI18n } from '../i18n';

interface LoadErrorProps {
  /** Already translated. */
  what: string;
  error: string | undefined;
  onRetry: () => void;
}

/** Shows a failed request with a retry button, or nothing without an error. */
export function LoadError({ what, error, onRetry }: LoadErrorProps) {
  const { t } = useI18n();
  if (error === undefined) return null;
  return (
    <Alert
      type="error"
      showIcon
      title={t('Could not load: {what}', { what })}
      description={error}
      action={
        <Button size="small" onClick={onRetry}>
          {t('Retry')}
        </Button>
      }
    />
  );
}
