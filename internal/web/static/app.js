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

document.addEventListener("alpine:init", () => {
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

window.spritesConfirm = confirmAction;

document.addEventListener("submit", (event) => {
  const form = event.target;
  const question = form.dataset.confirm;
  if (!question) return;
  event.preventDefault();
  const submit = () => form.submit();
  if (!confirmAction(question, submit) && window.confirm(question)) submit();
});
