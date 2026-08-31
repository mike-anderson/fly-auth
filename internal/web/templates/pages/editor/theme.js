/** The editor's duskfox look (EdenEast/nightfox.nvim), used in both app themes. */
const editorTheme = (() => {
  const P = {
    bg0: "#191726", bg1: "#232136", bg2: "#2d2a45", bg3: "#373354", bg4: "#4b4673",
    fg1: "#e0def4", fg2: "#cdcbe0", fg3: "#6e6a86",
    sel0: "#433c59", sel1: "#63577d", comment: "#817c9c",
    red: "#eb6f92", green: "#a3be8c", yellow: "#f6c177", blue: "#569fba",
    magenta: "#c4a7e7", cyan: "#9ccfd8", orange: "#ea9a97", pink: "#eb98c3",
  };

  /**
   * Build the theme extensions from the caller's loaded CodeMirror modules —
   * this file is a classic script and cannot import them itself.
   * @param {Object} cm the loaded modules: {view, language, highlight}
   * @returns {Array} extensions for EditorView
   */
  const build = (cm) => {
    const { EditorView } = cm.view;
    const { HighlightStyle, syntaxHighlighting } = cm.language;
    const { tags } = cm.highlight;

    const theme = EditorView.theme({
      // Set on the editor root so the gutter scales with the text.
      "&": { backgroundColor: P.bg1, color: P.fg1, height: "100%", fontSize: "0.8em" },
      ".cm-scroller": { fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace" },
      ".cm-content": { caretColor: P.fg1 },
      ".cm-cursor, .cm-dropCursor": { borderLeftColor: P.fg1 },
      "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection":
        { backgroundColor: P.sel0 },
      ".cm-activeLine": { backgroundColor: P.bg2 },
      ".cm-gutters": { backgroundColor: P.bg0, color: P.fg3, border: "none" },
      ".cm-activeLineGutter": { backgroundColor: P.bg2, color: P.fg2 },
      ".cm-panels": { backgroundColor: P.bg0, color: P.fg1 },
      ".cm-panels.cm-panels-top": { borderBottom: `1px solid ${P.bg3}` },
      ".cm-panels.cm-panels-bottom": { borderTop: `1px solid ${P.bg3}` },
      ".cm-panel input, .cm-panel button, .cm-panel select": {
        backgroundColor: P.bg1, color: P.fg1, border: `1px solid ${P.bg4}`, borderRadius: "4px",
      },
      ".cm-panel button:hover": { backgroundColor: P.bg3 },
      ".cm-searchMatch": { backgroundColor: P.sel1, outline: `1px solid ${P.bg4}` },
      ".cm-searchMatch.cm-searchMatch-selected": { backgroundColor: P.yellow, color: P.bg0 },
      ".cm-selectionMatch": { backgroundColor: P.sel0 },
      "&.cm-focused .cm-matchingBracket": { backgroundColor: P.bg3, outline: `1px solid ${P.bg4}` },
      "&.cm-focused .cm-nonmatchingBracket": { color: P.red },
      ".cm-tooltip": { backgroundColor: P.bg0, color: P.fg1, border: `1px solid ${P.bg3}` },
    }, { dark: true });

    const highlight = HighlightStyle.define([
      { tag: [tags.keyword, tags.modifier, tags.controlKeyword, tags.moduleKeyword], color: P.magenta },
      { tag: [tags.string, tags.special(tags.string), tags.docString], color: P.green },
      { tag: [tags.number, tags.bool, tags.atom, tags.null, tags.unit], color: P.orange },
      { tag: [tags.regexp, tags.escape], color: P.yellow },
      { tag: [tags.function(tags.variableName), tags.function(tags.propertyName), tags.macroName], color: P.blue },
      { tag: [tags.typeName, tags.className, tags.namespace, tags.attributeName], color: P.yellow },
      { tag: [tags.propertyName, tags.labelName], color: P.cyan },
      { tag: [tags.variableName, tags.definition(tags.variableName)], color: P.fg1 },
      { tag: [tags.tagName, tags.angleBracket], color: P.red },
      { tag: [tags.operator, tags.operatorKeyword, tags.punctuation, tags.separator], color: P.fg2 },
      { tag: [tags.comment, tags.lineComment, tags.blockComment], color: P.comment, fontStyle: "italic" },
      { tag: [tags.meta, tags.annotation, tags.processingInstruction], color: P.comment },
      { tag: tags.heading, color: P.blue, fontWeight: "bold" },
      { tag: [tags.link, tags.url], color: P.cyan, textDecoration: "underline" },
      { tag: tags.emphasis, fontStyle: "italic" },
      { tag: tags.strong, fontWeight: "bold" },
      { tag: tags.strikethrough, textDecoration: "line-through" },
      { tag: tags.invalid, color: P.red },
    ]);

    return [theme, syntaxHighlighting(highlight)];
  };

  return Object.freeze({ build });
})();
