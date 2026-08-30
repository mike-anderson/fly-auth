/** The file explorer's live-update socket. */
const filesWatch = (() => {
  const RECONNECT_BASE_MS = 1000;
  const RECONNECT_MAX_MS = 15000;
  const RECONNECT_MAX_TRIES = 6;

  /**
   * A reconnecting fs-watch socket. Events only mean "something changed under
   * here", so onChange takes no detail: react with a refresh rather than trying
   * to patch individual rows.
   * @param {object} opts
   * @param {() => string} opts.url same-origin watch path, read afresh on every open
   * @param {() => void} opts.onChange
   * @param {(status: "connecting"|"live"|"offline"|"paused") => void} opts.onStatus
   * @returns {{open: () => void, close: () => void, reconnect: () => void}}
   */
  const create = ({ url, onChange, onStatus }) => {
    let socket = null;
    let retries = 0;
    let timer = 0;

    const close = () => {
      clearTimeout(timer);
      if (!socket) return;
      const old = socket;
      socket = null;
      try {
        old.close();
      } catch (e) {
        /* ignore */
      }
    };

    const schedule = () => {
      if (document.visibilityState !== "visible") return;
      if (retries >= RECONNECT_MAX_TRIES) return;
      const delay = Math.min(RECONNECT_MAX_MS, RECONNECT_BASE_MS * 2 ** retries);
      retries += 1;
      clearTimeout(timer);
      timer = setTimeout(open, delay);
    };

    const open = () => {
      close();
      if (document.visibilityState !== "visible") {
        onStatus("offline");
        return;
      }
      onStatus("connecting");

      let ws;
      try {
        ws = new WebSocket(window.spritesWS(url()));
      } catch (e) {
        schedule();
        return;
      }
      socket = ws;

      // Every handler bails once this socket is no longer the current one, so a
      // superseded connection cannot write status or refresh over its successor.
      ws.addEventListener("open", () => {
        if (socket !== ws) return;
        onStatus("live");
        retries = 0;
      });
      ws.addEventListener("message", () => {
        if (socket !== ws) return;
        onChange();
      });
      ws.addEventListener("close", (event) => {
        if (socket !== ws) return;
        socket = null;
        if (event.reason === "idle" || event.code === 1000) {
          // The gateway ends an idle watch itself, so a forgotten tab stops
          // pinging a sleeping sprite awake. Wait for user intent to resume:
          // the status button, a load()/refresh, or the tab going visible.
          retries = 0;
          onStatus("paused");
          return;
        }
        onStatus("offline");
        schedule();
      });
    };

    /** Reopen from scratch, forgetting the backoff so far. */
    const reconnect = () => {
      retries = 0;
      open();
    };

    return { open, close, reconnect };
  };

  return Object.freeze({ create });
})();
