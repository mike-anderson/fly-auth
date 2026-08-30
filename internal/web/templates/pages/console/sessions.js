const consoleSessions = (() => {
  /**
   * @typedef {Object} Session
   * @property {string} id
   * @property {string} command
   * @property {string} workdir
   * @property {boolean} is_active
   */

  /**
   * Fetch the sessions list.
   * @param {string} url the page's `sessions` route
   * @returns {Promise<Session[]|null>} null on any failure, so a caller can leave current tabs in place
   */
  const list = async (url) => {
    try {
      const resp = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
      if (!resp.ok) throw new Error("bad status");
      const data = await resp.json();
      return Array.isArray(data?.sessions) ? data.sessions : null;
    } catch (e) {
      return null;
    }
  };

  /**
   * @param {string} url the session's `kill` route
   * @param {string} csrf
   * @returns {Promise<boolean>} whether the kill succeeded
   */
  const kill = async (url, csrf) => {
    try {
      const resp = await fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: { Accept: "application/json", "X-CSRF-Token": csrf },
      });
      return resp.ok;
    } catch (e) {
      return false;
    }
  };

  /**
   * Sessions ordered by id so tabs keep their position; the API orders by activity.
   * @param {Session[]} sessions
   * @returns {Session[]}
   */
  const sortById = (sessions) => sessions.slice().sort((a, b) => Number(a.id) - Number(b.id));

  /**
   * @param {Session[]} sessions
   * @param {string} id
   * @returns {boolean}
   */
  const exists = (sessions, id) => sessions.some((s) => s.id === id);

  /**
   * Which session to attach to: the remembered one while it lasts, else the
   * sprite's most recently used one. "" means "start a shell", so it is only
   * ever returned when the sprite has no session to join.
   * @param {Session[]} sessions
   * @param {string} id the remembered session id
   * @returns {string}
   */
  const resume = (sessions, id) => {
    if (exists(sessions, id)) return id;
    const recent = sessions.slice().sort((a, b) => {
      if (a.is_active !== b.is_active) return a.is_active ? -1 : 1;
      return (Date.parse(b.last_activity) || 0) - (Date.parse(a.last_activity) || 0);
    })[0];
    return recent ? recent.id : "";
  };

  return Object.freeze({ list, kill, sortById, exists, resume });
})();
