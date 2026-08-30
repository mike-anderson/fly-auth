// Runs synchronously in <head> so the first paint has the right theme. Only
// an explicit light/dark choice sets data-theme; "system" leaves it to daisyUI.
(function () {
  try {
    const mode = JSON.parse(localStorage.getItem("themeMode"));
    if (mode === "light" || mode === "dark") document.documentElement.dataset.theme = mode;
  } catch (e) {
    /* unset or unavailable */
  }
})();

/** @param {string|undefined} value comma-separated list @returns {string[]} trimmed, non-empty */
const split = (value) => (value || "").split(",").map((s) => s.trim()).filter(Boolean);

/**
 * A same-origin path as a ws:// or wss:// URL, matching the page's own scheme.
 * @param {string} path e.g. "/console/sandbox/ws" or "/files/sandbox/watch?path=%2F"
 * @returns {string}
 */
const wsURL = (path) => `${location.protocol === "https:" ? "wss:" : "ws:"}//${location.host}${path}`;

/** How long a self-clearing flash toast stays up. */
const FLASH_MS = 5000;

document.addEventListener("alpine:init", () => {
  // Option row classes live here in full: Tailwind scans static/ as source, and
  // a class assembled from parts would be tree-shaken away.
  const OPTION = "flex w-full cursor-pointer justify-start rounded-selector px-3 py-2 text-left text-sm font-semibold break-all";
  const OPTION_ACTIVE = "flex w-full cursor-pointer justify-start rounded-selector bg-primary-soft px-3 py-2 text-left text-sm font-semibold break-all text-primary-soft-text";

  /**
   * Suggestion combobox over any text input (x-data="combobox", drawn by the
   * "combobox" partial). The popup is a daisyUI dropdown, opened by focus
   * and suppressed when nothing matches; the roles follow the WAI-ARIA
   * combobox pattern. It owns no field of its own: `value` is exposed with
   * x-modelable, so the host binds x-model to its own property, and picking or
   * pressing Enter dispatches "combobox-submit" for the host to act on.
   */
  Alpine.data("combobox", function () {
    return {
      value: "",
      options: [],
      focused: false,
      // Escape hides the list without moving focus; typing brings it back.
      dismissed: false,
      active: -1,

      init() {
        this.options = split(this.$el.dataset.options);
        // A half-typed entry would otherwise be lost: this input is not a
        // form field, so nothing else carries it. Hold the submit until the
        // host has folded the value into the fields that are.
        this.$el.closest("form")?.addEventListener("submit", (event) => {
          if (!this.value.trim()) return;
          event.preventDefault();
          if (!this.valid()) return;
          this.$dispatch("combobox-submit");
          this.$nextTick(() => event.target.submit());
        });
      },

      get matches() {
        const query = this.value.trim().toLowerCase();
        const found = this.options.filter((option) => option.toLowerCase().includes(query)).slice(0, 8);
        return found.map((option, index) => ({
          value: option,
          id: `${this.$refs.entry.id}-option-${index}`,
          // Precomputed: the class constants are out of the template's reach.
          selected: index === this.active ? "true" : "false",
          class: index === this.active ? OPTION_ACTIVE : OPTION,
        }));
      },
      get open() {
        return this.focused && !this.dismissed && this.matches.length > 0;
      },
      get expanded() {
        return this.open ? "true" : "false";
      },
      // daisyUI otherwise reveals .dropdown-content on :focus-within alone, which
      // can disagree with `open`; "dropdown-open" ties its state to this one.
      get openClass() {
        return this.open ? "dropdown-open" : "";
      },
      get activeID() {
        return this.open && this.active >= 0 ? this.matches[this.active].id : null;
      },

      onFocus() {
        this.focused = true;
      },
      onInput() {
        this.dismissed = false;
        this.active = -1;
      },
      onBlur() {
        this.focused = false;
        this.active = -1;
      },
      close() {
        this.dismissed = true;
        this.active = -1;
      },
      next() {
        this.step(1);
      },
      prev() {
        this.step(-1);
      },
      step(delta) {
        this.dismissed = false;
        const count = this.matches.length;
        if (!count) return;
        // count + 1 states, the extra one being -1 (nothing highlighted), so
        // arrowing off either end returns to whatever was typed.
        const states = count + 1;
        this.active = ((this.active + 1 + delta + states) % states) - 1;
      },
      /** Enter takes the highlighted option, or the typed text when there is none. */
      commit() {
        if (this.active >= 0) {
          this.pick(this.matches[this.active]);
          return;
        }
        this.submit();
      },
      pick(option) {
        this.value = option.value;
        this.close();
        this.submit();
      },
      valid() {
        if (this.$refs.entry.checkValidity()) return true;
        this.$refs.entry.reportValidity();
        return false;
      },
      // $nextTick first: picking an option assigns `value`, and both the input's
      // own validity and the host's copy only catch up when x-model's effect
      // runs. Validating before that reads the half-typed text instead.
      submit() {
        this.$nextTick(() => {
          if (this.valid()) this.$dispatch("combobox-submit");
        });
      },
    };
  });

  /**
   * Flash toast (x-data="flash", drawn by the "flash" partial). Errors and
   * warnings carry data-sticky and wait to be dismissed, since they explain a
   * failure the reader needs; anything else clears itself.
   */
  Alpine.data("flash", function () {
    return {
      open: true,
      init() {
        // A flash is one-shot, but ?ok= would resurrect it on every reload.
        const url = new URL(location.href);
        if (url.searchParams.has("ok")) {
          url.searchParams.delete("ok");
          history.replaceState(history.state, "", url);
        }
        if (!this.$el.dataset.sticky) setTimeout(() => this.close(), FLASH_MS);
      },
      close() {
        this.open = false;
      },
    };
  });

  /** Theme button (x-data="theme") cycling system → light → dark. */
  Alpine.data("theme", function () {
    return {
      mode: this.$persist("system").as("themeMode"),
      get isSystem() { return this.mode === "system"; },
      get isLight() { return this.mode === "light"; },
      get isDark() { return this.mode === "dark"; },
      get title() { return `Theme: ${this.mode}`; },
      cycle() {
        this.mode = { system: "light", light: "dark", dark: "system" }[this.mode] || "system";
        if (this.mode === "system") delete document.documentElement.dataset.theme;
        else document.documentElement.dataset.theme = this.mode;
      },
    };
  });
});

/**
 * Open the shared <dialog id="confirm"> from layout.html.
 * @param {string} question
 * @param {() => void} onConfirm
 * @returns {boolean} false when the dialog is unavailable, so callers can fall back to window.confirm
 */
const confirmAction = (question, onConfirm) => {
  const dialog = document.getElementById("confirm");
  if (!dialog || typeof dialog.showModal !== "function") return false;

  document.getElementById("confirm-message").textContent = question;
  const okBtn = document.getElementById("confirm-ok");
  const cancelBtn = document.getElementById("confirm-cancel");

  const cleanup = () => {
    okBtn.removeEventListener("click", onOk);
    cancelBtn.removeEventListener("click", onCancel);
    dialog.removeEventListener("cancel", onCancel);
  };
  const onOk = () => {
    cleanup();
    dialog.close();
    onConfirm();
  };
  const onCancel = () => {
    cleanup();
    dialog.close();
  };

  okBtn.addEventListener("click", onOk);
  cancelBtn.addEventListener("click", onCancel);
  dialog.addEventListener("cancel", onCancel);
  dialog.showModal();
  return true;
};

window.spritesWS = wsURL;
window.spritesConfirm = confirmAction;

document.addEventListener("submit", (event) => {
  const form = event.target;
  const question = form.dataset.confirm;
  if (!question) return;
  event.preventDefault();
  const submit = () => form.submit();
  if (!confirmAction(question, submit) && window.confirm(question)) submit();
});
