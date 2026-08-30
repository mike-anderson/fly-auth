const consoleTerminal = (() => {
  /** duskfox palette. The panel is always dark regardless of page theme. */
  const THEME = {
    background: "#232136", foreground: "#e0def4", cursor: "#e0def4", cursorAccent: "#232136", selectionBackground: "#433c59",
    black: "#393552", red: "#eb6f92", green: "#a3be8c", yellow: "#f6c177", blue: "#569fba", magenta: "#c4a7e7", cyan: "#9ccfd8", white: "#e0def4",
    brightBlack: "#47407d", brightRed: "#f083a2", brightGreen: "#b1d196", brightYellow: "#f9cb8c", brightBlue: "#65b1cd", brightMagenta: "#ccb1ed", brightCyan: "#a6dae3", brightWhite: "#e2e0f7",
  };

  /**
   * Type size for a viewport width. A phone buys columns with legibility:
   * at 13px a 390px screen fits 47 of them, which wraps most command output.
   * @param {number} width
   * @returns {number}
   */
  const fontSizeFor = (width) => {
    if (width < 480) return 10;
    return width < 768 ? 12 : 13;
  };

  /**
   * Build an xterm.js terminal wired to the fit addon, opened on `el`.
   * @param {HTMLElement} el
   * @returns {{term: Object, fit: Object, fitNow: () => void}}
   */
  const createTerminal = (el) => {
    const term = new window.Terminal({
      cursorBlink: true,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, 'Liberation Mono', monospace",
      fontSize: fontSizeFor(window.innerWidth),
      theme: THEME,
    });
    const fit = new window.FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(el);
    // The DOM renderer injects a per-cell colour stylesheet at runtime,
    // which style-src blocks; the canvas renderer paints from THEME.
    // (static/xterm.css is the layout stylesheet and is needed either way.)
    try {
      term.loadAddon(new window.CanvasAddon.CanvasAddon());
    } catch (e) {
      /* addon unavailable: xterm falls back to its DOM renderer */
    }

    /**
     * Whether the renderer's pixel buffers are out of step with the size it
     * has laid them out at. The canvas addon sizes them in device pixels when
     * the character size changes but in CSS pixels when the grid resizes, so
     * after a resize it rasterises glyphs at device scale into a buffer a
     * devicePixelRatio too small and draws them that many times too large —
     * 2x or 3x on a phone.
     * @returns {boolean}
     */
    const misscaled = () => {
      const canvas = el.querySelector("canvas");
      const width = canvas && parseFloat(canvas.style.width);
      return Boolean(width) && Math.abs(canvas.width - width * window.devicePixelRatio) > 1;
    };

    /**
     * Put the buffers back in step. A font size that changes and changes back
     * is the public trigger for the sizing the addon gets right, and it has to
     * run after the pending resize: alongside one, the two assignments
     * coalesce into no change at all and trigger nothing.
     * @param {number} [attempts] frames to keep checking for
     */
    const rescale = (attempts = 3) => {
      window.requestAnimationFrame(() => {
        if (!misscaled()) return;
        const size = term.options.fontSize;
        term.options.fontSize = size + 1;
        term.options.fontSize = size;
        if (attempts > 1) rescale(attempts - 1);
      });
    };

    const fitNow = () => {
      const size = fontSizeFor(window.innerWidth);
      if (term.options.fontSize !== size) term.options.fontSize = size;
      try {
        fit.fit();
      } catch (e) {
        return; /* not laid out yet; x-resize will retry */
      }
      rescale();
    };

    // A resolution query only matches the one ratio, so each change arms the
    // next watch. Covers a window dragged between displays of differing
    // density, not just a page that loaded at one.
    const watchPixelRatio = () => {
      window.matchMedia(`(resolution: ${window.devicePixelRatio}dppx)`).addEventListener(
        "change",
        () => {
          rescale();
          fitNow();
          watchPixelRatio();
        },
        { once: true },
      );
    };

    watchPixelRatio();

    return { term, fit, fitNow };
  };

  /**
   * POSIX basename: trailing slashes stripped, last segment returned.
   * @param {string} path
   * @returns {string} "" for "" or "/"
   */
  const basename = (path) => {
    const trimmed = (path || "").replace(/\/+$/, "");
    return trimmed.slice(trimmed.lastIndexOf("/") + 1);
  };

  /**
   * @param {string} path
   * @returns {boolean} whether path is a user's home directory itself
   */
  const isHomeDir = (path) => path === "~" || /\/home\/[^/]+$/.test(path);

  /**
   * Working directory from a bash window title ("user@host: /etc/apt").
   * @param {string} title
   * @returns {string} "" when the title is not a prompt title
   */
  const promptPath = (title) => {
    const at = (title || "").lastIndexOf(": ");
    if (at === -1 || title.slice(0, at).indexOf("@") === -1) return "";
    return title.slice(at + 2).trim();
  };

  return Object.freeze({ THEME, createTerminal, basename, isHomeDir, promptPath });
})();
