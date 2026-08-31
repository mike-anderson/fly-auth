/**
 * Zoom-and-pan math for the preview page. Pure: the component owns the state
 * {scale, tx, ty} and applies transformOf() to the element itself — through
 * the CSSOM, since a style attribute would need a CSP the page does not carry.
 */
const previewZoom = (() => {
  const MIN_SCALE = 0.05;
  const MAX_SCALE = 32;

  /** @param {number} scale @returns {number} */
  const clampScale = (scale) => Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale));

  /**
   * The scale that fits the whole image in the viewport. Never above 1: a tiny
   * icon blown up to fill the screen is not a useful first look.
   * @param {number} natW @param {number} natH natural image size
   * @param {number} viewW @param {number} viewH viewport size
   * @returns {number}
   */
  const fitScale = (natW, natH, viewW, viewH) =>
    natW > 0 && natH > 0 ? clampScale(Math.min(1, viewW / natW, viewH / natH)) : 1;

  /**
   * State that shows the image centered at this scale.
   * @returns {{scale: number, tx: number, ty: number}}
   */
  const centered = (scale, natW, natH, viewW, viewH) => ({
    scale,
    tx: (viewW - natW * scale) / 2,
    ty: (viewH - natH * scale) / 2,
  });

  /**
   * Rescale by factor keeping the viewport point (cx, cy) fixed, so the pixel
   * under the cursor stays under the cursor.
   * @param {{scale: number, tx: number, ty: number}} state
   * @param {number} factor
   * @param {number} cx @param {number} cy viewport-relative anchor
   * @returns {{scale: number, tx: number, ty: number}}
   */
  const zoomAt = (state, factor, cx, cy) => {
    const scale = clampScale(state.scale * factor);
    const applied = scale / state.scale;
    return {
      scale,
      tx: cx - (cx - state.tx) * applied,
      ty: cy - (cy - state.ty) * applied,
    };
  };

  /** @param {{scale: number, tx: number, ty: number}} state @returns {{scale: number, tx: number, ty: number}} */
  const panBy = (state, dx, dy) => ({ ...state, tx: state.tx + dx, ty: state.ty + dy });

  /** @param {{scale: number, tx: number, ty: number}} state @returns {string} CSS transform value */
  const transformOf = (state) => `translate(${state.tx}px, ${state.ty}px) scale(${state.scale})`;

  return Object.freeze({ clampScale, fitScale, centered, zoomAt, panBy, transformOf });
})();
