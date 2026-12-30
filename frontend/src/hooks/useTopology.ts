// Live topology data. The normal source is the server-sent event stream; while it
// is down, for example behind a proxy that buffers responses, the hook polls.
import { useEffect, useState } from 'react';
import { errorMessage, getTopology, openTopologyStream } from '../api/client';
import type { TopologySnapshot } from '../api/client';

const POLL_MS = 5_000;
// The server sends an event every 2 seconds. Longer silence means that the
// connection is dead, even if the browser still regards it as open.
const SILENCE_MS = 8_000;
const RECONNECT_MS = 30_000;

export interface TopologyState {
  /** Last snapshot; kept when the connection is lost. */
  data: TopologySnapshot | undefined;
  /** Message of the latest poll if it failed. */
  error: string | undefined;
  /** Whether data arrives through the stream instead of polling. */
  live: boolean;
}

export function useTopology(): TopologyState {
  const [state, setState] = useState<TopologyState>({ data: undefined, error: undefined, live: false });

  useEffect(() => {
    const controller = new AbortController();
    let source: EventSource | undefined;
    let silenceTimer: number | undefined;
    let pollTimer: number | undefined;
    let reconnectTimer: number | undefined;
    let polling = false;

    const poll = async () => {
      try {
        const data = await getTopology(controller.signal);
        // The stream may have recovered in the meantime and is newer.
        if (!polling) return;
        setState({ data, error: undefined, live: false });
      } catch (cause) {
        if (!polling) return;
        // Polling also detects an expired session: the client then shows the login
        // page, which EventSource could not do, as it hides the status code.
        setState((current) => ({ ...current, error: errorMessage(cause), live: false }));
      }
      pollTimer = window.setTimeout(() => void poll(), POLL_MS);
    };

    const stopPolling = () => {
      polling = false;
      window.clearTimeout(pollTimer);
    };

    // Closes the stream instead of relying on the browser's own reconnect, which
    // gives up for good after an HTTP error.
    const fallBack = () => {
      source?.close();
      window.clearTimeout(silenceTimer);
      window.clearTimeout(reconnectTimer);
      reconnectTimer = window.setTimeout(connect, RECONNECT_MS);
      if (!polling) {
        polling = true;
        void poll();
      }
    };

    const watchSilence = () => {
      window.clearTimeout(silenceTimer);
      silenceTimer = window.setTimeout(fallBack, SILENCE_MS);
    };

    function connect() {
      source = openTopologyStream();
      source.onmessage = (event: MessageEvent<string>) => {
        stopPolling();
        watchSilence();
        setState({ data: JSON.parse(event.data) as TopologySnapshot, error: undefined, live: true });
      };
      source.onerror = fallBack;
      watchSilence();
    }
    connect();

    return () => {
      stopPolling();
      controller.abort();
      source?.close();
      window.clearTimeout(silenceTimer);
      window.clearTimeout(reconnectTimer);
    };
  }, []);

  return state;
}
