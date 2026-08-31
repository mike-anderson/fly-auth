/**
 * CodeMirror 6 assembly for the editor page. Specifiers here are bare; the
 * editor template's import map resolves each to one esm.sh externalize-all URL
 * (https://esm.sh/*pkg@version), so the browser resolves every transitive
 * import through that same map. One URL per package is what guarantees one
 * module instance — and instance identity is load-bearing, because CM's facets,
 * node props and highlight tags are compared by object identity, so a second
 * copy of @codemirror/state silently breaks extension resolution.
 *
 * esm.sh's ?deps= pinning cannot do this: the entry build and the deps-encoded
 * builds siblings resolve to are different URLs, so state loads twice.
 */
const editorCM = (() => {
  const CORE = {
    state: "@codemirror/state",
    view: "@codemirror/view",
    commands: "@codemirror/commands",
    language: "@codemirror/language",
    search: "@codemirror/search",
    highlight: "@lezer/highlight",
  };

  /** @param {string} spec bare specifier, resolved by the page's import map @returns {Promise<Object>} */
  const load = (spec) => import(spec);

  let corePromise = null;
  /** The six core modules, fetched once, as {state, view, commands, language, search, highlight}. */
  const core = () => {
    corePromise ??= Promise.all(Object.values(CORE).map(load)).then((mods) => {
      const byName = {};
      Object.keys(CORE).forEach((name, i) => { byName[name] = mods[i]; });
      return byName;
    });
    return corePromise;
  };

  /**
   * @typedef {Object} Lang
   * @property {string} label shown in the status line
   * @property {(m: Object) => Object} use picks the extension off the loaded package
   * @property {string} pkg bare package specifier
   */

  /** @type {Object<string, Lang>} one entry per extension, loaded only when opened */
  const LANGS = (() => {
    const lang = (label, pkg, use) => ({ label, pkg, use });
    const js = lang("JavaScript", "@codemirror/lang-javascript", (m) => m.javascript());
    const jsx = lang("JSX", js.pkg, (m) => m.javascript({ jsx: true }));
    const ts = lang("TypeScript", js.pkg, (m) => m.javascript({ typescript: true }));
    const tsx = lang("TSX", js.pkg, (m) => m.javascript({ typescript: true, jsx: true }));
    const html = lang("HTML", "@codemirror/lang-html", (m) => m.html());
    const yaml = lang("YAML", "@codemirror/lang-yaml", (m) => m.yaml());
    const md = lang("Markdown", "@codemirror/lang-markdown", (m) => m.markdown());
    const xml = lang("XML", "@codemirror/lang-xml", (m) => m.xml());
    return {
      js, mjs: js, cjs: js, jsx, ts, tsx,
      py: lang("Python", "@codemirror/lang-python", (m) => m.python()),
      html, htm: html,
      css: lang("CSS", "@codemirror/lang-css", (m) => m.css()),
      json: lang("JSON", "@codemirror/lang-json", (m) => m.json()),
      md, markdown: md,
      yaml, yml: yaml,
      go: lang("Go", "@codemirror/lang-go", (m) => m.go()),
      sql: lang("SQL", "@codemirror/lang-sql", (m) => m.sql()),
      xml, svg: xml,
      rs: lang("Rust", "@codemirror/lang-rust", (m) => m.rust()),
    };
  })();

  /** @param {string} path @returns {Lang|undefined} */
  const langOf = (path) => {
    const name = path.split("/").pop();
    const dot = name.lastIndexOf(".");
    return dot > 0 ? LANGS[name.slice(dot + 1).toLowerCase()] : undefined;
  };

  /**
   * Build an editor in `parent` and return a handle the page component drives.
   * The cspNonce facet must be in this initial list: styles mounted before the
   * facet exists get no nonce and are dropped by the CSP.
   *
   * @param {Object} opts
   * @param {Element} opts.parent
   * @param {string} opts.doc
   * @param {string} opts.nonce the page's CSP nonce
   * @param {string} opts.path decides the language
   * @param {() => void} opts.onDirty called on every document change
   * @param {() => void} opts.onSave called for Mod-s
   * @returns {Promise<Object>} {language, undo, redo, openSearch, setWrap, text, focus, destroy}
   */
  const create = async ({ parent, doc, nonce, path, onDirty, onSave }) => {
    const cm = await core();
    const { EditorState, Compartment } = cm.state;
    const { EditorView, keymap, lineNumbers, highlightActiveLine, highlightActiveLineGutter, drawSelection } = cm.view;
    const { defaultKeymap, historyKeymap, history, indentWithTab } = cm.commands;
    const { bracketMatching, indentOnInput } = cm.language;
    const { searchKeymap, highlightSelectionMatches, openSearchPanel } = cm.search;

    const wrap = new Compartment();
    const langHolder = new Compartment();
    const state = EditorState.create({
      doc,
      extensions: [
        EditorView.cspNonce.of(nonce),
        lineNumbers(),
        highlightActiveLine(),
        highlightActiveLineGutter(),
        drawSelection(),
        history(),
        bracketMatching(),
        indentOnInput(),
        highlightSelectionMatches(),
        keymap.of([
          { key: "Mod-s", run: () => { onSave(); return true; } },
          ...defaultKeymap, ...historyKeymap, ...searchKeymap, indentWithTab,
        ]),
        editorTheme.build(cm),
        wrap.of([]),
        langHolder.of([]),
        EditorView.updateListener.of((update) => { if (update.docChanged) onDirty(); }),
      ],
    });
    const view = new EditorView({ state, parent });

    const lang = langOf(path);
    if (lang) {
      load(lang.pkg)
        .then((m) => view.dispatch({ effects: langHolder.reconfigure(lang.use(m)) }))
        // A language that fails to load leaves a working plain-text editor.
        .catch(() => {});
    }

    return {
      language: lang ? lang.label : "Plain text",
      undo: () => cm.commands.undo(view),
      redo: () => cm.commands.redo(view),
      openSearch: () => openSearchPanel(view),
      /** @param {boolean} on */
      setWrap: (on) => view.dispatch({ effects: wrap.reconfigure(on ? EditorView.lineWrapping : []) }),
      text: () => view.state.doc.toString(),
      focus: () => view.focus(),
      destroy: () => view.destroy(),
    };
  };

  return Object.freeze({ create });
})();
