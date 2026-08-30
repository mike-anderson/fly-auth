/**
 * Shared Neon auth SDK wrapper for the standalone auth pages and the account
 * page. No Alpine, no `this` — every export is a plain function; pages own
 * their own x-data components and call these directly.
 *
 * Convention: every wrapper resolves to the SDK's `result.data` (or the
 * whole result when there is no `data` key) on success, and throws an
 * `Error` on failure — carrying the SDK's message, and its `code` when the
 * SDK gave one (see `unverified`).
 */
const neon = (() => {
  let clientPromise = null;

  /** @returns {Promise<object>} the Neon auth client, loaded on demand and memoised. */
  const client = () => {
    if (!clientPromise) {
      clientPromise = import("https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth")
        .then((sdk) => sdk.createAuthClient(new URL("/api/auth", location.origin).href, { fetchOptions: { credentials: "include" } }));
    }
    return clientPromise;
  };

  /**
   * @param {{error?: {message?: string, code?: string}, data?: any}} result an SDK call result
   * @param {string} fallback message to use when the SDK gave none
   * @returns {any} result.data, or result itself when it carries no data key
   */
  const unwrap = (result, fallback) => {
    if (result?.error) {
      const error = new Error(result.error.message || fallback);
      error.code = result.error.code;
      throw error;
    }
    return result?.data ?? result;
  };

  /** @param {"google"|"github"} provider @param {string} callbackURL @returns {Promise<any>} */
  const social = async (provider, callbackURL) => {
    const auth = await client();
    return unwrap(await auth.signIn.social({ provider, callbackURL }), "Unable to start sign-in.");
  };

  /** @param {string} email @param {string} password @returns {Promise<any>} */
  const signInEmail = async (email, password) => {
    const auth = await client();
    return unwrap(await auth.signIn.email({ email, password }), "Unable to sign in.");
  };

  /** @param {string} phoneNumber @returns {Promise<any>} */
  const sendPhoneOtp = async (phoneNumber) => {
    const auth = await client();
    return unwrap(await auth.phoneNumber.sendOtp({ phoneNumber }), "Unable to send code.");
  };

  /** @param {string} phoneNumber @param {string} code @returns {Promise<any>} */
  const verifyPhoneOtp = async (phoneNumber, code) => {
    const auth = await client();
    return unwrap(await auth.phoneNumber.verify({ phoneNumber, code }), "Unable to verify code.");
  };

  /** @param {string} email @returns {Promise<any>} */
  const sendEmailOtp = async (email) => {
    const auth = await client();
    return unwrap(await auth.emailOtp.sendVerificationOtp({ email, type: "email-verification" }), "Unable to send code.");
  };

  /** @param {string} email @param {string} otp @returns {Promise<any>} */
  const verifyEmailOtp = async (email, otp) => {
    const auth = await client();
    return unwrap(await auth.emailOtp.verifyEmail({ email, otp }), "Unable to verify code.");
  };

  /** @param {string} email @param {string} callbackURL @param {string} [name] @returns {Promise<any>} */
  const magicLink = async (email, callbackURL, name) => {
    const auth = await client();
    const payload = { email, callbackURL };
    if (name) payload.name = name;
    return unwrap(await auth.signIn.magicLink(payload), "Unable to send sign-in link.");
  };

  /** @param {object} payload email, password, name, and optionally phoneNumber @returns {Promise<any>} */
  const signUpEmail = async (payload) => {
    const auth = await client();
    return unwrap(await auth.signUp.email(payload), "Unable to create account.");
  };

  /** @param {string} email @param {string} redirectTo @returns {Promise<any>} */
  const requestPasswordReset = async (email, redirectTo) => {
    const auth = await client();
    return unwrap(await auth.requestPasswordReset({ email, redirectTo }), "Unable to send reset link.");
  };

  /** @param {string} newPassword @param {string} token @returns {Promise<any>} */
  const resetPassword = async (newPassword, token) => {
    const auth = await client();
    return unwrap(await auth.resetPassword({ newPassword, token }), "Unable to reset password.");
  };

  /** @param {object} fields e.g. {name} or {phoneNumber} @returns {Promise<any>} */
  const updateUser = async (fields) => {
    const auth = await client();
    return unwrap(await auth.updateUser(fields), "Unable to update profile.");
  };

  /** @param {string} currentPassword @param {string} newPassword @returns {Promise<any>} */
  const changePassword = async (currentPassword, newPassword) => {
    const auth = await client();
    return unwrap(await auth.changePassword({ currentPassword, newPassword }), "Unable to update password.");
  };

  /** @returns {Promise<any>} the current session */
  const getSession = async () => {
    const auth = await client();
    return unwrap(await auth.getSession(), "Unable to establish Neon session.");
  };

  /** @returns {Promise<string>} an access token from /api/auth/token, for when the session carries none */
  const accessToken = async () => {
    const response = await fetch("/api/auth/token", { credentials: "same-origin" });
    const body = await response.json();
    if (!response.ok) throw new Error(body.message || "Unable to retrieve access token.");
    if (!body.token) throw new Error("No access token returned.");
    return body.token;
  };

  /** @param {Error} error a rejection from one of this module's calls @returns {boolean} whether it means "verify your email first" */
  const unverified = (error) => (error.code || "").includes("EMAIL_NOT_VERIFIED") || /not verified/i.test(error.message || "");

  return Object.freeze({
    client, social, signInEmail, sendPhoneOtp, verifyPhoneOtp, sendEmailOtp, verifyEmailOtp,
    magicLink, signUpEmail, requestPasswordReset, resetPassword, updateUser, changePassword,
    getSession, accessToken, unverified,
  });
})();
