// Synchronous theme bootstrap: runs before first paint (script is in <head>,
// not deferred) so there is no flash of the wrong theme.
(function () {
  function preferred() {
    try {
      var stored = localStorage.getItem("theme");
      if (stored === "light" || stored === "dark") return stored;
    } catch (e) {
      /* localStorage unavailable (private mode, etc.) */
    }
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  }

  function apply() {
    document.documentElement.dataset.theme = preferred();
  }

  apply();

  if (window.matchMedia) {
    var mq = window.matchMedia("(prefers-color-scheme: dark)");
    var onChange = function () {
      // Only auto-follow the OS when the user has not made an explicit choice.
      try {
        if (!localStorage.getItem("theme")) apply();
      } catch (e) {
        apply();
      }
    };
    if (mq.addEventListener) mq.addEventListener("change", onChange);
    else if (mq.addListener) mq.addListener(onChange);
  }
})();

document.addEventListener("alpine:init", function () {
  Alpine.data("theme", function () {
    return {
      dark: document.documentElement.dataset.theme === "dark",
      toggle: function () {
        this.dark = !this.dark;
        var next = this.dark ? "dark" : "light";
        document.documentElement.dataset.theme = next;
        try {
          localStorage.setItem("theme", next);
        } catch (e) {
          /* ignore */
        }
      },
    };
  });
});

// Shared confirm dialog for htmx actions (hx-confirm), since Alpine CSP mode
// forbids inline expressions and the browser's window.confirm is blocked by
// some embedders. No inline handlers: everything is wired here.
document.addEventListener("htmx:confirm", function (evt) {
  var dialog = document.getElementById("confirm");
  if (!dialog || typeof dialog.showModal !== "function") return; // fall back to default confirm
  if (!evt.detail.question) return;

  evt.preventDefault();

  var message = document.getElementById("confirm-message");
  if (message) message.textContent = evt.detail.question;

  var okBtn = document.getElementById("confirm-ok");
  var cancelBtn = document.getElementById("confirm-cancel");

  function cleanup() {
    okBtn.removeEventListener("click", onOk);
    cancelBtn.removeEventListener("click", onCancel);
    dialog.removeEventListener("cancel", onCancel);
  }
  function onOk() {
    cleanup();
    dialog.close();
    evt.detail.issueRequest(true);
  }
  function onCancel() {
    cleanup();
    dialog.close();
  }

  okBtn.addEventListener("click", onOk);
  cancelBtn.addEventListener("click", onCancel);
  dialog.addEventListener("cancel", onCancel);

  dialog.showModal();
});
