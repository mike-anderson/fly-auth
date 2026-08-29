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

  // Tab strip classes — full strings, never assembled, so the tree-shaken
  // Tailwind build (docs/UI_CLASSES.md) keeps them. The selected tab's
  // colours are the exact duskfox panel/foreground literals from the
  // terminal theme above, so the tab visually fuses with the panel below it;
  // .console-tab-fused (input.css) adds the two outside-the-box fillets that
  // curve that fill into the strip, and z-10 puts them over its neighbours.
  var TAB_SELECTED =
    "console-tab-fused group relative z-10 flex shrink-0 cursor-pointer items-center gap-2 rounded-t-[10px] border border-b-0 border-base-300 bg-[#232136] px-3 py-2 text-[12.5px] font-semibold whitespace-nowrap text-[#e0def4] select-none";
  var TAB_LIVE =
    "group relative flex shrink-0 cursor-pointer items-center gap-2 rounded-t-[10px] border border-b-0 border-transparent px-3 py-2 text-[12.5px] font-semibold whitespace-nowrap text-base-content hover:bg-base-300/50 select-none";
  var TAB_IDLE =
    "group relative flex shrink-0 cursor-pointer items-center gap-2 rounded-t-[10px] border border-b-0 border-transparent px-3 py-2 text-[12.5px] font-semibold whitespace-nowrap text-faint hover:bg-base-300/40 select-none";
  var TAB_LABEL = "max-w-[10rem] truncate";
  var TAB_KILL =
    "flex size-4 shrink-0 items-center justify-center rounded-full text-inherit opacity-60 hover:bg-error-bg hover:text-error-text hover:opacity-100";
  var TAB_PENDING_SPINNER = "loading loading-spinner loading-xs shrink-0";
  var TAB_NEW =
    "flex shrink-0 items-center justify-center gap-1 self-center rounded-[10px] px-2.5 py-[7px] text-muted hover:bg-base-300/50 hover:text-base-content";

  // basename mirrors POSIX basename: trailing slashes stripped, last
  // remaining path segment returned ("" for "/" or "").
  function basename(path) {
    if (!path) return "";
    var trimmed = path.replace(/\/+$/, "");
    if (!trimmed) return "";
    var at = trimmed.lastIndexOf("/");
    return at === -1 ? trimmed : trimmed.slice(at + 1);
  }

  // isHomeDir matches "~" or a path ending in /home/<something> with nothing
  // after it (i.e. the workdir IS a user's home, not a subdirectory of one).
  function isHomeDir(path) {
    return path === "~" || /\/home\/[^/]+$/.test(path);
  }

  // sessionLabel implements the label rule from the console tabs contract:
  // connected-session live title (text after the last ": ") wins over the
  // static workdir; then home/root/basename/command/"shell" in that order.
  // promptPath returns the working directory out of the shell's own window
  // title ("user@host: /etc/apt"), and "" for any other title. bash re-emits
  // that title every time it draws a prompt, which is what tells us a command
  // has finished; a program that sets its own title (vim, less, top) does not
  // match, so it does not look like a prompt.
  function promptPath(title) {
    if (!title) return "";
    var at = title.lastIndexOf(": ");
    if (at === -1) return "";
    if (title.slice(0, at).indexOf("@") === -1) return "";
    return title.slice(at + 2).trim();
  }

  function sessionLabel(path, command) {
    if (!path) return basename(command) || "shell";
    if (path === "/") return "/";
    if (isHomeDir(path)) return "~";
    return basename(path) || "shell";
  }

  // sortSessions returns a copy ordered by session id: numerically when the
  // ids are numbers (they are small integers today) and lexicographically
  // otherwise, so an unexpected id shape still gets a stable position rather
  // than jumping around. Returns a new array — the caller's order is left
  // alone, since only the tab strip cares about this.
  function sortSessions(sessions) {
    return sessions.slice().sort(function (a, b) {
      var na = parseInt(a.id, 10);
      var nb = parseInt(b.id, 10);
      var aNum = !isNaN(na) && String(na) === String(a.id);
      var bNum = !isNaN(nb) && String(nb) === String(b.id);
      if (aNum && bNum) return na - nb;
      if (aNum) return -1;
      if (bNum) return 1;
      return String(a.id) < String(b.id) ? -1 : String(a.id) > String(b.id) ? 1 : 0;
    });
  }

  function cloneIcon(templateId) {
    var tpl = document.getElementById(templateId);
    var node = tpl && tpl.content && tpl.content.firstElementChild;
    return node ? node.cloneNode(true) : null;
  }

  function consoleTerm() {
    return {
      status: "connecting",
      exitCode: null,
      errorText: "",
      sessionID: "",
      sessions: [],
      liveTitle: "",
      // notice is a transient failure message for actions that are not the
      // connection itself (a failed kill), so it never overwrites the
      // connection status — you can kill an idle tab while attached to
      // another. killing guards against a double-click firing two kills.
      notice: "",
      killing: {},
      // pending marks a session the sprite has not named yet: a new shell has
      // no id until session_info arrives, which can take a couple of seconds
      // on a paused sprite. Without a tab for it, clicking + looks inert.
      pending: false,
      // The API only ever reports the session's launch command, so a running
      // program has to be recognised here: what was typed at the prompt, held
      // until the shell draws the next prompt.
      typedLine: "",
      runningPending: "",
      runningLabel: "",

      init: function () {
        var root = this.$el;
        this.wsPath = root.dataset.wsPath || "";
        this.app = root.dataset.app || "";
        this.idleMinutes = parseInt(root.dataset.idleMinutes, 10) || 0;
        this.sessionsPath = root.dataset.sessionsPath || "";
        this.csrf = root.dataset.csrf || "";
        this.tabsEl = document.getElementById("console-tabs");
        this.termEl = document.getElementById("terminal");
        this.ws = null;

        try {
          this.sessions = JSON.parse(root.dataset.sessions || "[]") || [];
        } catch (e) {
          this.sessions = [];
        }
        this.renderTabs();

        var self = this;
        document.addEventListener("visibilitychange", function () {
          if (document.visibilityState === "visible") self.fetchSessions();
        });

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
        // Render to a canvas rather than to per-cell DOM. The DOM renderer
        // gets its colours and font from a stylesheet xterm generates at
        // runtime, which this page's style-src drops — the terminal then
        // paints in the page's own font and text colour, unreadable on the
        // dark panel. The canvas renderer takes them from the theme above, so
        // the strict policy costs nothing.
        try {
          this.term.loadAddon(new window.CanvasAddon.CanvasAddon());
        } catch (e) {
          /* addon unavailable: xterm falls back to its DOM renderer */
        }
        try {
          this.fit.fit();
        } catch (e) {
          /* container not laid out yet; the resize listener will retry */
        }

        this.term.onData(this.onData.bind(this));
        this.term.onResize(this.onResize.bind(this));
        this.term.onTitleChange(function (title) {
          self.liveTitle = title || "";
          // A prompt title means the shell is back and whatever ran is done.
          if (promptPath(self.liveTitle)) self.endRunning();
          self.renderTabs();
        });

        var resizeTimer = null;
        function refit() {
          clearTimeout(resizeTimer);
          resizeTimer = setTimeout(function () {
            self.fitNow();
          }, 100);
        }
        window.addEventListener("resize", refit);
        // The window is not the only thing that resizes the terminal: the
        // panel is sized in dvh and by its siblings, so watch the element
        // itself. Without this a terminal fitted before layout settled keeps
        // its wrong row count, and a full-screen program (vim) draws into it.
        if (window.ResizeObserver) {
          new window.ResizeObserver(refit).observe(this.termEl);
        }
        // Cell height depends on the font, so the first fit can be measured
        // against a fallback face and be wrong once the real one lands.
        if (document.fonts && document.fonts.ready) {
          document.fonts.ready.then(function () {
            self.fitNow();
          });
        }

        var stored = "";
        try {
          stored = sessionStorage.getItem(storageKey(this.app)) || "";
        } catch (e) {
          /* storage unavailable (private mode) */
        }
        // Only auto-attach to a session id that is actually still listed;
        // dead sessions (exit, kill, cold pause) simply stop appearing.
        if (stored && sessionExists(this.sessions, stored)) {
          this.connect(stored);
        } else {
          this.connect("");
        }
      },

      get noticeClass() {
        return this.notice ? "" : "hidden";
      },

      showNotice: function (text) {
        var self = this;
        this.notice = text;
        clearTimeout(this.noticeTimer);
        this.noticeTimer = setTimeout(function () {
          self.notice = "";
        }, 6000);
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
        // A new shell gets a placeholder tab until the sprite names it; an
        // attach can highlight its real tab straight away.
        this.pending = !sessionID;
        this.endRunning();
        this.liveTitle = "";
        if (sessionID) this.sessionID = sessionID;
        this.renderTabs();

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
          this.pending = false;
          this.renderTabs();
          return;
        }
        ws.binaryType = "arraybuffer";
        this.ws = ws;
        var self = this;

        ws.addEventListener("open", function () {
          if (self.ws !== ws) return;
          // session_info (or an error) arrives as the first text frame; the
          // status stays "connecting"/"waking" until then.
          //
          // The URL carried whatever the size was when the socket was dialled,
          // and attaching inherits the session's own dimensions, so state the
          // real size now. Otherwise a full-screen program draws into a
          // viewport of the wrong height.
          self.fitNow();
          self.sendResize();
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
          // Closing before session_info means the session was never named, so
          // the placeholder tab has nothing to become.
          var wasPending = self.pending;
          self.pending = false;
          if (wasPending) self.renderTabs();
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
          if (self.pending) {
            self.pending = false;
            self.renderTabs();
          }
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
            this.liveTitle = "";
            this.pending = false;
            var newID = String(msg.session_id || "");
            this.storeSession(newID);
            // Adopt the session now rather than waiting for the refresh below,
            // so the placeholder becomes a real tab in one step instead of
            // blinking out and back. The refresh fills in the workdir the
            // label wants.
            if (newID && !sessionExists(this.sessions, newID)) {
              this.sessions = this.sessions.concat([
                { id: newID, command: msg.command || "", workdir: "", active: true },
              ]);
            }
            this.setStatus("connected");
            this.renderTabs();
            this.fetchSessions();
            break;
          case "exit":
            this.exitCode = typeof msg.exit_code === "number" ? msg.exit_code : null;
            this.setStatus("exited");
            this.storeSession("");
            this.renderTabs();
            break;
          case "error":
            this.errorText = msg.error || "";
            this.setStatus("error");
            break;
          case "detached":
            this.setStatus("detached");
            this.renderTabs();
            break;
          default:
            break; // forward-compatible: unknown text frames are ignored
        }
      },

      onData: function (data) {
        if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
        this.noteTyped(data);
        var bytes = new TextEncoder().encode(data);
        this.ws.send(bytes);
      },

      // noteTyped follows the line being typed at the prompt so the tab can
      // name what is running. It deliberately does nothing once something is
      // running, or on the alternate screen: those keystrokes belong to the
      // program, not to a command line.
      noteTyped: function (data) {
        if (this.runningPending || this.runningLabel) return;
        if (this.term && this.term.buffer && this.term.buffer.active.type === "alternate") return;
        for (var i = 0; i < data.length; i++) {
          var ch = data[i];
          if (ch === "\r" || ch === "\n") {
            var word = this.typedLine.trim().split(/\s+/)[0] || "";
            this.typedLine = "";
            // "FOO=1 vim" starts with an assignment rather than the command;
            // rather than parse a shell line, leave the tab on its directory.
            if (word.indexOf("=") !== -1) word = "";
            if (word) this.startRunning(basename(word));
          } else if (ch === "\x7f" || ch === "\b") {
            this.typedLine = this.typedLine.slice(0, -1);
          } else if (ch < " ") {
            // Ctrl-C, Ctrl-D, arrows and the like: the line is no longer ours
            // to reconstruct, so drop it rather than guess.
            this.typedLine = "";
          } else {
            this.typedLine += ch;
          }
        }
      },

      // startRunning waits before relabelling: `ls` finishes long before the
      // delay is up, and a tab that flickers on every command is worse than
      // one that only names what actually lingers.
      startRunning: function (command) {
        var self = this;
        this.runningPending = command;
        clearTimeout(this.runningTimer);
        this.runningTimer = setTimeout(function () {
          if (!self.runningPending) return;
          self.runningLabel = self.runningPending;
          self.renderTabs();
        }, 400);
      },

      endRunning: function () {
        clearTimeout(this.runningTimer);
        this.runningPending = "";
        this.typedLine = "";
        if (this.runningLabel) {
          this.runningLabel = "";
          this.renderTabs();
        }
      },

      onResize: function (size) {
        this.sendResize(size.cols, size.rows);
      },

      // fitNow re-measures and, when the size actually changed, onResize
      // forwards it. Safe to call at any time: before the terminal is open it
      // simply throws and is ignored.
      fitNow: function () {
        if (!this.fit) return;
        try {
          this.fit.fit();
        } catch (e) {
          /* not laid out yet; a later observation will retry */
        }
      },

      sendResize: function (cols, rows) {
        if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !this.term) return;
        this.ws.send(
          JSON.stringify({
            type: "resize",
            cols: cols || this.term.cols,
            rows: rows || this.term.rows,
          })
        );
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

      // fetchSessions refreshes the tab strip from the live session list. A
      // failed request (cold sprite, transient 502/503) leaves whatever tabs
      // are already rendered in place rather than blanking the strip.
      fetchSessions: function () {
        if (!this.sessionsPath) return;
        var self = this;
        fetch(this.sessionsPath, { credentials: "same-origin", headers: { Accept: "application/json" } })
          .then(function (resp) {
            if (!resp.ok) throw new Error("bad status");
            return resp.json();
          })
          .then(function (data) {
            if (data && Array.isArray(data.sessions)) {
              self.sessions = data.sessions;
              self.renderTabs();
            }
          })
          .catch(function () {
            /* keep the existing tabs; nothing to resync with */
          });
      },

      // killSession asks first, through the same modal the dashboard uses for
      // destructive actions (app.js owns it; window.confirm is the fallback
      // for a page without the layout dialog).
      killSession: function (id, label) {
        var self = this;
        var question =
          "Kill the " + (label ? "“" + label + "” " : "") + "session? Anything running in it stops.";
        function run() {
          self.performKill(id);
        }
        if (window.spritesConfirm && window.spritesConfirm(question, run)) return;
        if (window.confirm(question)) run();
      },

      // performKill drops the tab immediately and reconciles afterwards. The
      // kill itself takes ~2.4s — an interactive shell ignores SIGTERM, so
      // the sprite waits out the grace period before SIGKILL — and leaving a
      // dead tab on screen for that long reads as a broken button. On failure
      // the tab comes back and says why.
      performKill: function (id) {
        var self = this;
        if (this.killing[id]) return;
        this.killing[id] = true;

        var wasAttached = id === this.sessionID;
        var removed = null;
        this.sessions = this.sessions.filter(function (s) {
          if (s.id !== id) return true;
          removed = s;
          return false;
        });
        this.renderTabs();
        // Switching away is the one thing a rollback cannot undo, but a failed
        // kill leaves the session listed, so it is one click to go back.
        if (wasAttached) {
          var next = sortSessions(this.sessions)[0];
          this.connect(next ? next.id : "");
        }

        function restore(message) {
          if (removed && !sessionExists(self.sessions, id)) {
            self.sessions = self.sessions.concat([removed]);
            self.renderTabs();
          }
          self.showNotice(message);
        }

        fetch(this.sessionsPath + "/" + encodeURIComponent(id) + "/kill", {
          method: "POST",
          credentials: "same-origin",
          headers: {
            Accept: "application/json",
            "Content-Type": "application/x-www-form-urlencoded",
          },
          body: "csrf=" + encodeURIComponent(this.csrf),
        })
          .then(function (resp) {
            // Without this an expired CSRF token or a 502 would read as a
            // successful kill and the tab would stay gone.
            if (!resp.ok) throw new Error("kill failed: " + resp.status);
            return resp.json().catch(function () {
              return {};
            });
          })
          .then(function (data) {
            if (data && Array.isArray(data.sessions)) {
              self.sessions = data.sessions;
              self.renderTabs();
              return;
            }
            // Killed, but the sprite could not be relisted; resync instead of
            // trusting the optimistic removal.
            self.fetchSessions();
          })
          .catch(function () {
            restore("Could not kill that session — it is still running.");
          })
          .finally(function () {
            delete self.killing[id];
          });
      },

      // renderTabs rebuilds the tab strip from this.sessions, plus a
      // trailing "+" tab. Built by hand (not Alpine x-for) since the CSP
      // build's templating is too limited for per-tab click/kill handlers.
      renderTabs: function () {
        if (!this.tabsEl) return;
        var self = this;
        this.tabsEl.textContent = "";

        // The API lists sessions by activity, so the order changes as you
        // switch tabs. Sort by session id instead: ids only ever grow, so a
        // tab keeps its position for as long as it exists.
        sortSessions(this.sessions).forEach(function (session) {
          var isSelected = session.id === self.sessionID;
          // A running program names the tab; otherwise it is the directory,
          // taken from the shell's live title when this is the tab we are
          // attached to and from the API's (also live) workdir when it is not.
          var path = "";
          if (isSelected && self.status === "connected") path = promptPath(self.liveTitle);
          if (!path) path = session.workdir || "";
          var label = sessionLabel(path, session.command);
          if (isSelected && self.runningLabel) label = self.runningLabel;

          var tab = document.createElement("div");
          tab.setAttribute("role", "tab");
          tab.setAttribute("data-session-tab", session.id);
          tab.className = isSelected ? TAB_SELECTED : session.active ? TAB_LIVE : TAB_IDLE;
          tab.title =
            "workdir: " + (session.workdir || "(unknown)") + "\ncommand: " + (session.command || "") + "\nsession: " + session.id;

          var labelEl = document.createElement("span");
          labelEl.className = TAB_LABEL;
          labelEl.textContent = label;
          tab.appendChild(labelEl);

          var killBtn = document.createElement("button");
          killBtn.type = "button";
          killBtn.className = TAB_KILL;
          killBtn.setAttribute("aria-label", "Kill session " + session.id);
          var killIcon = cloneIcon("tab-icon-x");
          if (killIcon) killBtn.appendChild(killIcon);
          killBtn.addEventListener("click", function (event) {
            event.stopPropagation();
            self.killSession(session.id, label);
          });
          tab.appendChild(killBtn);

          tab.addEventListener("click", function () {
            if (session.id !== self.sessionID) self.connect(session.id);
          });

          self.tabsEl.appendChild(tab);
        });

        if (this.pending) {
          var pendingTab = document.createElement("div");
          pendingTab.className = TAB_SELECTED;
          pendingTab.setAttribute("data-session-tab", "pending");
          pendingTab.title = "Starting a new session…";
          var spinner = document.createElement("span");
          spinner.className = TAB_PENDING_SPINNER;
          pendingTab.appendChild(spinner);
          var pendingLabel = document.createElement("span");
          pendingLabel.className = TAB_LABEL;
          pendingLabel.textContent = "starting…";
          pendingTab.appendChild(pendingLabel);
          this.tabsEl.appendChild(pendingTab);
        }

        var newTab = document.createElement("button");
        newTab.type = "button";
        newTab.className = TAB_NEW;
        newTab.setAttribute("aria-label", "New session");
        var plusIcon = cloneIcon("tab-icon-plus");
        if (plusIcon) newTab.appendChild(plusIcon);
        newTab.addEventListener("click", function () {
          self.fresh();
        });
        this.tabsEl.appendChild(newTab);
      },
    };
  }

  // sessionExists reports whether id is present in a parsed sessions array.
  function sessionExists(sessions, id) {
    return (
      Array.isArray(sessions) &&
      sessions.some(function (s) {
        return s && s.id === id;
      })
    );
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
