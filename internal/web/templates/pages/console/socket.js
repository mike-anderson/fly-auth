const consoleSocket = (() => {
  /**
   * Open a websocket and wire it to the given callbacks. `close()` marks the
   * handle dead first, so a socket superseded by a fresh `connect()` can
   * never call back into the component that dropped it.
   * @param {Object} opts
   * @param {string} opts.url
   * @param {() => void} opts.onOpen
   * @param {(data: Uint8Array) => void} opts.onBinary
   * @param {(data: string) => void} opts.onText
   * @param {(event: CloseEvent) => void} opts.onClose
   * @param {() => void} opts.onError
   * @returns {{send: (data: any) => void, close: () => void, isOpen: () => boolean}}
   */
  const open = ({ url, onOpen, onBinary, onText, onClose, onError }) => {
    const socket = new WebSocket(url);
    socket.binaryType = "arraybuffer";
    let live = true;

    socket.addEventListener("open", () => {
      if (live) onOpen();
    });
    socket.addEventListener("message", (event) => {
      if (!live) return;
      if (typeof event.data === "string") onText(event.data);
      else if (event.data instanceof ArrayBuffer) onBinary(new Uint8Array(event.data));
    });
    socket.addEventListener("close", (event) => {
      if (live) onClose(event);
    });
    socket.addEventListener("error", () => {
      if (live) onError();
    });

    return {
      send: (data) => {
        if (socket.readyState === WebSocket.OPEN) socket.send(data);
      },
      close: () => {
        live = false;
        try {
          socket.close();
        } catch (e) {
          /* ignore */
        }
      },
      isOpen: () => socket.readyState === WebSocket.OPEN,
    };
  };

  /**
   * What a close means: the gateway names an exit and an idle detach by
   * reason, and a clean 1000 without one is a detach too.
   * @param {CloseEvent} event
   * @returns {"exited"|"detached"|"error"}
   */
  const closeStatus = (event) => {
    if (event.reason === "exited") return "exited";
    return event.reason === "idle" || event.code === 1000 ? "detached" : "error";
  };

  return Object.freeze({ open, closeStatus });
})();
