// Copy button for the one-time API key banner. Alpine runs in CSP mode, so no
// expression may live in an attribute: the template only names this component
// (x-data="copyKey"), the element to read (x-ref="key"), the handler
// (x-on:click="copy") and the label binding (x-text="label").
//
// The page works without this file: the key is selectable text.
document.addEventListener("alpine:init", function () {
  Alpine.data("copyKey", function () {
    return {
      label: "Copy",
      copy: function () {
        var self = this;
        var node = this.$refs.key;
        if (!node) return;
        var text = node.textContent.trim();

        function done(ok) {
          self.label = ok ? "Copied" : "Press ⌘C";
          setTimeout(function () {
            self.label = "Copy";
          }, 2000);
        }

        // Fallback for insecure origins and older browsers: select the key and
        // ask the document to copy the selection.
        function legacy() {
          try {
            var range = document.createRange();
            range.selectNodeContents(node);
            var selection = window.getSelection();
            selection.removeAllRanges();
            selection.addRange(range);
            done(document.execCommand("copy"));
          } catch (e) {
            done(false);
          }
        }

        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(function () {
            done(true);
          }, legacy);
          return;
        }
        legacy();
      },
    };
  });
});
