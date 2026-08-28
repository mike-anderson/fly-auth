// Browser terminal for /console/<app>. Bridges xterm.js to the gateway's own
// WebSocket at data-ws-path (same origin, cookie auth — see
// internal/app/console.go and docs/CONSOLE_PROTOCOL.md).
//
// Alpine runs in CSP mode: no expressions in markup, only the component name
// (x-data="consoleTerm") and method/property names (x-on:click="reconnect",
// x-bind:class="dotClass", x-text="statusLabel"). Everything else lives here.
// This file is a plain classic script, loaded after the two xterm.js globals
// (window.Terminal, window.FitAddon.FitAddon) and before the deferred Alpine
// CSP bundle, so its alpine:init listener is registered in time.
(function () {
  // Full class strings, written out so the tree-shaken Tailwind build (see
  // docs/UI_CLASSES.md) keeps them — never assembled from parts.
  var DOT = {
    connecting: "inline-block size-2.5 rounded-full bg-warn-text animate-pulse",
    waking: "inline-block size-2.5 rounded-full bg-warn-text animate-pulse",
    connected: "inline-block size-2.5 rounded-full bg-success-text",
    detached: "inline-block size-2.5 rounded-full bg-muted",
    exited: "inline-block size-2.5 rounded-full bg-muted",
    error: "inline-block size-2.5 rounded-full bg-error-text",
  };

  var LABEL = {
    connecting: "connecting",
    waking: "waking sprite…",
    detached: "detached",
  };

  function storageKey(app) {
    return "console:" + app + ":session";
  }

  function consoleTerm() {
    return {
      status: "connecting",
      exitCode: null,
      errorText: "",
      sessionID: "",

      init: function () {
        var root = this.$el;
        this.wsPath = root.dataset.wsPath || "";
        this.app = root.dataset.app || "";
        this.idleMinutes = parseInt(root.dataset.idleMinutes, 10) || 0;
        this.termEl = document.getElementById("terminal");
        this.ws = null;

        if (!this.termEl || typeof window.Terminal !== "function") return;

        this.term = new window.Terminal({
          cursorBlink: true,
          fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, 'Liberation Mono', monospace",
          fontSize: 13,
          // duskfox (nightfox.nvim), the full 16-colour ANSI palette. It is
          // fixed, not derived from the page's light/dark theme: the terminal
          // panel is always dark, so its colours must read on #232136 in
          // either mode. Keep the panel's bg-[#232136] in console.html in
          // sync with `background` below.
          theme: {
            background: "#232136",
            foreground: "#e0def4",
            cursor: "#e0def4",
            cursorAccent: "#232136",
            selectionBackground: "#433c59",
            black: "#393552",
            red: "#eb6f92",
            green: "#a3be8c",
            yellow: "#f6c177",
            blue: "#569fba",
            magenta: "#c4a7e7",
            cyan: "#9ccfd8",
            white: "#e0def4",
            brightBlack: "#47407d",
            brightRed: "#f083a2",
            brightGreen: "#b1d196",
            brightYellow: "#f9cb8c",
            brightBlue: "#65b1cd",
            brightMagenta: "#ccb1ed",
            brightCyan: "#a6dae3",
            brightWhite: "#e2e0f7",
          },
        });
        this.fit = new window.FitAddon.FitAddon();
        this.term.loadAddon(this.fit);
        this.term.open(this.termEl);
        try {
          this.fit.fit();
        } catch (e) {
          /* container not laid out yet; the resize listener will retry */
        }

        this.term.onData(this.onData.bind(this));
        this.term.onResize(this.onResize.bind(this));

        var self = this;
        var resizeTimer = null;
        window.addEventListener("resize", function () {
          clearTimeout(resizeTimer);
          resizeTimer = setTimeout(function () {
            try {
              self.fit.fit();
            } catch (e) {
              /* ignore */
            }
          }, 150);
        });

        var stored = "";
        try {
          stored = sessionStorage.getItem(storageKey(this.app)) || "";
        } catch (e) {
          /* storage unavailable (private mode) */
        }
        // Only auto-attach to a session id that is actually still listed;
        // dead sessions (exit, kill, cold pause) simply stop appearing.
        if (stored && root.querySelector('#sessions [data-session="' + cssEscape(stored) + '"]')) {
          this.connect(stored);
        } else {
          this.connect("");
        }
      },

      get dotClass() {
        return DOT[this.status] || DOT.connecting;
      },

      get statusLabel() {
        if (this.status === "connected") {
          return this.sessionID ? "connected · session " + this.sessionID : "connected";
        }
        if (this.status === "exited") {
          return this.exitCode === null ? "exited" : "exited (" + this.exitCode + ")";
        }
        if (this.status === "error") {
          return this.errorText ? "error: " + this.errorText : "error";
        }
        return LABEL[this.status] || this.status;
      },

      setStatus: function (status) {
        this.status = status;
      },

      storeSession: function (id) {
        this.sessionID = id;
        try {
          if (id) sessionStorage.setItem(storageKey(this.app), id);
          else sessionStorage.removeItem(storageKey(this.app));
        } catch (e) {
          /* ignore */
        }
      },

      // connect opens a new websocket. sessionID "" starts a fresh shell;
      // otherwise it attaches to that session (scrollback replays as binary
      // frames the browser just streams straight into xterm).
      connect: function (sessionID) {
        if (!this.term || !this.wsPath) return;
        this.closeSocket();
        // A fresh shell starts blank and an attach replays the session's
        // scrollback, so whatever the previous socket drew is stale either way.
        this.term.reset();
        this.setStatus(sessionID ? "waking" : "connecting");
        this.errorText = "";
        this.exitCode = null;

        var proto = window.location.protocol === "https:" ? "wss:" : "ws:";
        var rows = this.term.rows || 24;
        var cols = this.term.cols || 80;
        var url = proto + "//" + window.location.host + this.wsPath + "?rows=" + rows + "&cols=" + cols;
        if (sessionID) url += "&session=" + encodeURIComponent(sessionID);

        var ws;
        try {
          ws = new WebSocket(url);
        } catch (e) {
          this.setStatus("error");
          this.errorText = "could not open a socket";
          return;
        }
        ws.binaryType = "arraybuffer";
        this.ws = ws;
        var self = this;

        ws.addEventListener("open", function () {
          if (self.ws !== ws) return;
          // session_info (or an error) arrives as the first text frame; the
          // status stays "connecting"/"waking" until then.
        });

        ws.addEventListener("message", function (event) {
          if (self.ws !== ws) return;
          if (typeof event.data === "string") {
            self.onText(event.data);
            return;
          }
          var bytes = event.data instanceof ArrayBuffer ? new Uint8Array(event.data) : null;
          if (bytes) self.term.write(bytes);
        });

        ws.addEventListener("close", function (event) {
          if (self.ws !== ws) return;
          self.ws = null;
          if (self.status === "exited") return; // already handled by the exit message
          var reason = event.reason || "";
          if (reason === "idle") {
            self.setStatus("detached");
          } else if (reason === "exited") {
            self.setStatus("exited");
            self.storeSession("");
          } else if (event.code === 1000) {
            self.setStatus("detached");
          } else {
            self.setStatus("error");
            self.errorText = reason || "connection closed";
          }
        });

        ws.addEventListener("error", function () {
          if (self.ws !== ws) return;
          self.setStatus("error");
          self.errorText = self.errorText || "websocket error";
        });
      },

      onText: function (raw) {
        var msg;
        try {
          msg = JSON.parse(raw);
        } catch (e) {
          return;
        }
        switch (msg.type) {
          case "session_info":
            this.storeSession(String(msg.session_id || ""));
            this.setStatus("connected");
            break;
          case "exit":
            this.exitCode = typeof msg.exit_code === "number" ? msg.exit_code : null;
            this.setStatus("exited");
            this.storeSession("");
            break;
          case "error":
            this.errorText = msg.error || "";
            this.setStatus("error");
            break;
          case "detached":
            this.setStatus("detached");
            break;
          default:
            break; // forward-compatible: unknown text frames are ignored
        }
      },

      onData: function (data) {
        if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
        var bytes = new TextEncoder().encode(data);
        this.ws.send(bytes);
      },

      onResize: function (size) {
        if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
        this.ws.send(JSON.stringify({ type: "resize", cols: size.cols, rows: size.rows }));
      },

      closeSocket: function () {
        if (this.ws) {
          var old = this.ws;
          this.ws = null;
          try {
            old.close();
          } catch (e) {
            /* ignore */
          }
        }
      },

      // reconnect re-attaches to the stored session, or starts fresh if none.
      reconnect: function () {
        this.connect(this.sessionID);
      },

      // fresh ("New session") drops any stored session id and starts a shell.
      fresh: function () {
        this.storeSession("");
        this.connect("");
      },

      clear: function () {
        if (this.term) this.term.clear();
      },

      // attach reads data-session off the clicked button, per session row.
      attach: function (event) {
        var el = event && event.target ? event.target.closest("[data-session]") : null;
        var id = el ? el.getAttribute("data-session") : "";
        if (!id) return;
        this.connect(id);
      },
    };
  }

  // cssEscape avoids pulling in CSS.escape polyfills; session ids are already
  // constrained server-side to [A-Za-z0-9_-], so a light touch is enough.
  function cssEscape(value) {
    return String(value).replace(/[^A-Za-z0-9_-]/g, "\\$&");
  }

  document.addEventListener("alpine:init", function () {
    window.Alpine.data("consoleTerm", consoleTerm);
  });

  // Relative "started X ago" labels for the <time> elements in the sessions
  // fragment (which htmx also swaps back in after a kill).
  function relativize(root) {
    (root || document).querySelectorAll("time[data-relative]").forEach(function (node) {
      var then = new Date(node.getAttribute("data-relative")).getTime();
      if (isNaN(then)) return;
      var seconds = Math.max(0, Math.round((Date.now() - then) / 1000));
      var text;
      if (seconds < 60) text = seconds + "s ago";
      else if (seconds < 3600) text = Math.round(seconds / 60) + "m ago";
      else if (seconds < 86400) text = Math.round(seconds / 3600) + "h ago";
      else text = Math.round(seconds / 86400) + "d ago";
      node.textContent = text;
    });
  }
  // This script tag sits at the end of <body>, so the DOM is already parsed
  // by the time it runs — no need to wait for DOMContentLoaded.
  relativize(document);
  document.body.addEventListener("htmx:afterSwap", function (event) {
    relativize(event.target);
  });
})();
