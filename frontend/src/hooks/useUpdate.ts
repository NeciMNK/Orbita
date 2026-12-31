// State and actions for updates of the panel, shared by the dashboard and the settings page.
//
// Data flow: the server searches for releases itself every few hours, so the hook only polls the
// cached result. After an installation it waits for the new version to answer and reloads the
// page, because the open tab still runs the old web UI.
import { App } from 'antd';
import { useState } from 'react';
import { applySystemUpdate, checkSystemUpdate, errorMessage, getHealth, getSystemUpdate } from '../api/client';
import type { SystemUpdate } from '../api/client';
import { useI18n } from '../i18n';
import { useApi } from './useApi';
import type { ApiState } from './useApi';

const POLL_MS = 60_000;
const RESTART_POLL_MS = 2000;
const RESTART_ATTEMPTS = 45;

/** Resolves to true once the panel answers with another version than before. */
async function waitForRestart(oldVersion: string): Promise<boolean> {
  for (let attempt = 0; attempt < RESTART_ATTEMPTS; attempt++) {
    await new Promise((resolve) => window.setTimeout(resolve, RESTART_POLL_MS));
    try {
      if ((await getHealth()).version !== oldVersion) return true;
    } catch {
      // Expected while the panel is down.
    }
  }
  return false;
}

export interface UpdateState {
  update: ApiState<SystemUpdate>;
  checking: boolean;
  /** From the start of the installation until the page reloads or the admin has to act. */
  applying: boolean;
  check: () => Promise<void>;
  apply: () => Promise<void>;
}

/** Loads the update status and provides the actions, which report their result as a message. */
export function useUpdate(): UpdateState {
  const { t } = useI18n();
  const { message } = App.useApp();
  const update = useApi(getSystemUpdate, POLL_MS);
  const [checking, setChecking] = useState(false);
  const [applying, setApplying] = useState(false);

  const check = async () => {
    setChecking(true);
    try {
      const status = await checkSystemUpdate();
      update.setData(status);
      if (status.update_available) {
        message.info(t('Update {version} is available', { version: status.latest_version }));
      } else {
        message.success(t('The panel is up to date'));
      }
    } catch (error) {
      message.error(errorMessage(error));
      update.reload(); // shows the stored error and its time
    } finally {
      setChecking(false);
    }
  };

  const apply = async () => {
    setApplying(true);
    try {
      const result = await applySystemUpdate();
      if (result.restarting) {
        message.loading(t('Version {version} is installed, the panel restarts...', { version: result.version }));
        if (await waitForRestart(result.previous_version)) {
          window.location.reload();
          return;
        }
        message.warning(t('The panel has not come back yet. Check its log on the server.'));
      } else {
        message.success(t('Version {version} is installed. Restart the panel to use it.', { version: result.version }));
      }
    } catch (error) {
      message.error(errorMessage(error));
    }
    update.reload();
    setApplying(false);
  };

  return { update, checking, applying, check, apply };
}
