// Chip editor for the app form's email lists. The form has two — "Allowed
// emails" and "Console access" — and each gets its own instance; every lookup
// is scoped to the component's own root, so the two never see each other.
//
// Progressive enhancement: the page always ships a real
// <input name="allowed_emails"> / <input name="console_emails"> holding a
// comma-separated list, and that input stays the only thing the form submits.
// With JavaScript this file hides it, shows the chip UI, and writes every
// change back into it — so the Go handler never learns the difference.
//
// Alpine runs in CSP mode: no expressions in the markup, only the component
// name and method names (x-data="allowedEmails", x-on:click="add"). Everything
// else lives here. This file is a plain classic script at the end of <body>,
// so it registers its alpine:init listener before the deferred Alpine bundle
// executes.
(function () {
  function normalize(value) {
    return value.trim().toLowerCase();
  }

  // parse turns "a@x.com, b@x.com" into a de-duplicated list.
  function parse(value) {
    var emails = [];
    value.split(",").forEach(function (part) {
      var email = normalize(part);
      if (email && emails.indexOf(email) === -1) emails.push(email);
    });
    return emails;
  }

  function allowedEmails() {
    return {
      emails: [],

      init: function () {
        var root = this.$el;
        this.plain = root.querySelector("[data-plain]");
        this.field = root.querySelector("[data-field]");
        this.editor = root.querySelector("[data-editor]");
        this.list = root.querySelector("[data-list]");
        this.empty = root.querySelector("[data-empty]");
        this.entry = root.querySelector("[data-entry]");
        this.chip = root.querySelector("[data-chip]");
        // Anything missing means the markup changed: leave the plain input
        // visible rather than hiding the only way to fill the field in.
        if (!this.plain || !this.field || !this.editor || !this.list || !this.empty || !this.entry || !this.chip) {
          return;
        }
        this.emails = parse(this.field.value);
        this.plain.hidden = true;
        this.editor.hidden = false;
        this.render();

        // A half-typed address is the one way this UI could lose data: the
        // entry box is not the submitted field. Fold it in on submit instead,
        // and block the submit if it is not a valid address.
        var form = this.$el.closest("form");
        if (form) {
          var self = this;
          form.addEventListener("submit", function (event) {
            if (!self.entry.value.trim()) return;
            if (!self.entry.checkValidity()) {
              event.preventDefault();
              self.entry.reportValidity();
              return;
            }
            self.add();
          });
        }
      },

      // add is bound to the Add button's click and to Enter in the entry box.
      add: function () {
        var email = normalize(this.entry.value);
        if (!email) return;
        // type="email" does the validating; nothing is added until it passes.
        if (!this.entry.checkValidity()) {
          this.entry.reportValidity();
          return;
        }
        if (this.emails.indexOf(email) === -1) this.emails.push(email);
        this.entry.value = "";
        this.entry.focus();
        this.render();
      },

      remove: function (email) {
        var at = this.emails.indexOf(email);
        if (at === -1) return;
        this.emails.splice(at, 1);
        this.render();
      },

      // render rebuilds the chips from this.emails and — the important half —
      // pushes the list back into the submitted input.
      render: function () {
        var self = this;
        this.field.value = this.emails.join(", ");
        this.list.textContent = "";
        this.emails.forEach(function (email) {
          var chip = self.chip.content.firstElementChild.cloneNode(true);
          chip.querySelector("[data-chip-email]").textContent = email;
          chip.querySelector("[data-chip-remove]").addEventListener("click", function () {
            self.remove(email);
          });
          self.list.appendChild(chip);
        });
        this.list.hidden = this.emails.length === 0;
        this.empty.hidden = this.emails.length !== 0;
      },
    };
  }

  document.addEventListener("alpine:init", function () {
    window.Alpine.data("allowedEmails", allowedEmails);
  });
})();
