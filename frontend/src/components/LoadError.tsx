import { Alert, Button } from 'antd';

interface LoadErrorProps {
  what: string;
  error: string | undefined;
  onRetry: () => void;
}

/** Shows a failed request with a retry button, or nothing without an error. */
export function LoadError({ what, error, onRetry }: LoadErrorProps) {
  if (error === undefined) return null;
  return (
    <Alert
      type="error"
      showIcon
      title={`Could not load ${what}`}
      description={error}
      action={
        <Button size="small" onClick={onRetry}>
          Retry
        </Button>
      }
    />
  );
}
