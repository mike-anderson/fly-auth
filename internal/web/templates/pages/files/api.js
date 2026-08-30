/** The file explorer's HTTP calls. */
const filesApi = (() => {
  /**
   * Message for a failed response body, shared by the fetch and XHR paths — the
   * auth middleware answers a bare-status 401/403 with no body at all, and any
   * other failure may or may not be the routes' own `{"error":...}` JSON.
   * @param {number} status
   * @param {string} bodyText
   * @returns {string}
   */
  const errorOf = (status, bodyText) => {
    if (status === 401 || status === 403) return "signed out — sign in again";
    try {
      return JSON.parse(bodyText).error || `HTTP ${status}`;
    } catch (e) {
      return `HTTP ${status}`;
    }
  };

  /**
   * @param {Response} resp a failed fetch response
   * @returns {Promise<string>}
   */
  const readError = async (resp) => errorOf(resp.status, await resp.text().catch(() => ""));

  /**
   * GET one of the read routes and return the decoded body, or throw with the
   * server's error message.
   * @param {string} url
   * @returns {Promise<Object>}
   */
  const getJSON = async (url) => {
    const resp = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
    if (!resp.ok) throw new Error(await readError(resp));
    return resp.json();
  };

  /**
   * POST JSON to one of the mutation routes and return the decoded body, or
   * throw with the server's error message.
   * @param {string} url
   * @param {Object} body
   * @param {string} csrf
   * @returns {Promise<Object>}
   */
  const request = async (url, body, csrf) => {
    const resp = await fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { Accept: "application/json", "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: JSON.stringify(body),
    });
    if (!resp.ok) throw new Error(await readError(resp));
    return resp.json();
  };

  /**
   * PUT one file's bytes to the write route. XHR rather than fetch: it is the
   * only way to observe upload progress.
   * @param {string} url
   * @param {string} csrf
   * @param {File} file
   * @param {(percent: number) => void} onProgress
   * @returns {Promise<void>} rejects with the server's error message
   */
  const uploadFile = (url, csrf, file, onProgress) =>
    new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open("PUT", url);
      xhr.setRequestHeader("X-CSRF-Token", csrf);
      xhr.setRequestHeader("Content-Type", "application/octet-stream");

      xhr.upload.addEventListener("progress", (event) => {
        if (event.lengthComputable) onProgress(Math.round((event.loaded / event.total) * 100));
      });
      xhr.addEventListener("load", () => {
        if (xhr.status >= 200 && xhr.status < 300) resolve();
        else reject(new Error(errorOf(xhr.status, xhr.responseText)));
      });
      xhr.addEventListener("error", () => reject(new Error("network error")));

      xhr.send(file);
    });

  return Object.freeze({ errorOf, getJSON, request, uploadFile });
})();
