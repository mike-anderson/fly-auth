/**
 * @typedef {Object} Entry
 * @property {string} name
 * @property {string} path
 * @property {number} size
 * @property {string} mode
 * @property {string} modTime
 * @property {boolean} isDir
 */
const filesFormat = (() => {
  /**
   * @typedef {Object} Segment
   * @property {string} path
   * @property {string} crumb
   * @property {boolean} last
   * @property {string} class the varying half of the crumb button's classes
   */

  const SIZE_UNITS = ["B", "KB", "MB", "GB", "TB"];
  /** How many of each unit make up the next one, smallest first; anything past the last is years. */
  const STEPS = [[60, "second"], [60, "minute"], [24, "hour"], [30, "day"], [12, "month"]];
  const RELATIVE = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  const CRUMB_LINK = "text-muted hover:bg-base-300/60 hover:text-base-content";
  const CRUMB_LAST = "text-base-content";

  /**
   * POSIX join of a directory and a name; dir "/" does not double the slash.
   * @param {string} dir
   * @param {string} name
   * @returns {string}
   */
  const joinPath = (dir, name) => (dir === "/" ? `/${name}` : `${dir}/${name}`);

  /**
   * Breadcrumb segments for an absolute path, root first.
   * @param {string} path
   * @returns {Segment[]}
   */
  const segmentsOf = (path) => {
    const parts = (path || "/").split("/").filter(Boolean);
    const segment = (segPath, label, last) => ({
      path: segPath,
      // The root's label is a slash already, so it never gains a separator.
      crumb: last || label === "/" ? label : `${label} /`,
      last,
      class: last ? CRUMB_LAST : CRUMB_LINK,
    });
    const segs = [segment("/", "/", parts.length === 0)];
    let cur = "";
    parts.forEach((part, i) => {
      cur += `/${part}`;
      segs.push(segment(cur, part, i === parts.length - 1));
    });
    return segs;
  };

  /**
   * @param {number} bytes
   * @returns {string} e.g. "4.2 KB"
   */
  const humanSize = (bytes) => {
    if (!Number.isFinite(bytes)) return "—";
    if (bytes < 1024) return `${bytes} B`;
    const unit = Math.min(SIZE_UNITS.length - 1, Math.floor(Math.log2(bytes) / 10));
    const value = bytes / 1024 ** unit;
    return `${value.toFixed(value < 10 ? 1 : 0)} ${SIZE_UNITS[unit]}`;
  };

  /**
   * @param {string} iso
   * @returns {string} coarse relative time, e.g. "3 days ago"
   */
  const relativeTime = (iso) => {
    const then = Date.parse(iso);
    if (Number.isNaN(then)) return "—";
    let value = Math.max(0, (Date.now() - then) / 1000);
    for (const [size, unit] of STEPS) {
      if (value < size) return RELATIVE.format(-Math.round(value), unit);
      value /= size;
    }
    return RELATIVE.format(-Math.round(value), "year");
  };

  const IMAGE_EXTS = new Set(["png", "jpg", "jpeg", "gif", "webp", "avif", "bmp", "ico"]);

  /**
   * What a browser can do with a file, by extension.
   * @param {string} name
   * @returns {"image"|"svg"|"pdf"|"html"|"other"} "other" still opens in the
   *   editor, which does its own binary check; only the kinds a browser renders
   *   natively get a preview.
   */
  const kindOf = (name) => {
    const dot = name.lastIndexOf(".");
    // A dotfile like .gitignore has no extension, not an empty one.
    if (dot <= 0) return "other";
    const ext = name.slice(dot + 1).toLowerCase();
    if (IMAGE_EXTS.has(ext)) return "image";
    if (ext === "svg") return "svg";
    if (ext === "pdf") return "pdf";
    if (ext === "html" || ext === "htm") return "html";
    return "other";
  };

  /**
   * @param {Entry} entry
   * @returns {Entry & {sizeLabel: string, modLabel: string, canEdit: boolean, canPreview: boolean, openWith: "dir"|"edit"|"preview"|"download"}}
   *   `openWith` is where a click on the row's name goes. Viewing wins over
   *   editing for anything with a viewer — an SVG opens rendered, not as
   *   markup — and editing stays one click away in the row's own menu.
   */
  const decorate = (entry) => {
    const kind = entry.isDir ? "" : kindOf(entry.name);
    const canEdit = !entry.isDir && kind !== "image" && kind !== "pdf";
    const canPreview = kind === "image" || kind === "svg" || kind === "pdf" || kind === "html";
    return {
      ...entry,
      sizeLabel: entry.isDir ? "—" : humanSize(entry.size),
      modLabel: relativeTime(entry.modTime),
      canEdit,
      canPreview,
      openWith: entry.isDir ? "dir" : canPreview ? "preview" : canEdit ? "edit" : "download",
    };
  };

  return Object.freeze({ joinPath, segmentsOf, humanSize, relativeTime, kindOf, decorate });
})();
