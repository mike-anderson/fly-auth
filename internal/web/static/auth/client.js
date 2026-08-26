import { createAuthClient } from "https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth";
const auth = createAuthClient(new URL("/api/auth", location.origin).href, { fetchOptions: { credentials: "include" } });
const params = new URLSearchParams(location.search);
const returnTo = params.get("return_to") || "/";
const status = document.getElementById("status");
const say = (message, isError) => {
  status.textContent = message;
  status.classList.toggle("error", Boolean(isError));
};
const show = (el, visible) => { if (el) el.hidden = !visible; };
const completeURL = () => {
  const url = new URL("/auth/complete", location.origin);
  url.searchParams.set("return_to", returnTo);
  return url;
};
const main = document.getElementById("main");
if (main) {
  const $ = (id) => document.getElementById(id);
  const signinForm = $("signin-form");
  const signupForm = $("signup-form");
  const otpForm = $("otp-form");
  const resetForm = $("reset-form");
  const emailInput = $("email");
  const passwordInput = $("password");
  const phoneInput = $("phone");
  let phoneMode = false;
  let otpContext = null;

  const social = (id, provider) => {
    $(id).addEventListener("click", async () => {
      $(id).disabled = true;
      say("Redirecting to " + provider + "...");
      const result = await auth.signIn.social({ provider, callbackURL: completeURL().href });
      if (result?.error) {
        say(result.error.message || "Unable to start sign-in.", true);
        $(id).disabled = false;
      }
    });
  };
  social("google", "google");
  social("github", "github");

  const setMode = (signUp) => {
    $("tab-signin").classList.toggle("active", !signUp);
    $("tab-signup").classList.toggle("active", signUp);
    show(signinForm, !signUp);
    show(signupForm, signUp);
    show($("alt-magic"), !signUp && !phoneMode);
    show($("alt-phone"), !signUp);
    say("");
  };
  $("tab-signin").addEventListener("click", () => setMode(false));
  $("tab-signup").addEventListener("click", () => setMode(true));

  const setPhoneMode = (on) => {
    phoneMode = on;
    show($("signin-identifier"), !on);
    show($("phone-row"), on);
    show($("alt-magic"), !on);
    $("phone-mode").textContent = on ? "Use email and password instead" : "Use a phone code instead";
    $("signin-submit").textContent = on ? "Text me a sign-in code" : "Sign in";
    if (on) {
      emailInput.removeAttribute("required");
      passwordInput.removeAttribute("required");
      phoneInput.setAttribute("required", "");
    } else {
      phoneInput.removeAttribute("required");
    }
    say("");
  };
  $("phone-mode").addEventListener("click", () => setPhoneMode(!phoneMode));

  const beginOtp = (context, prompt) => {
    otpContext = context;
    $("otp-prompt").textContent = prompt;
    $("otp-submit").textContent = context === "phone" ? "Sign in" : "Verify email";
    show(main, false);
    show(otpForm, true);
    $("otp").focus();
  };

  signinForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    const submit = $("signin-submit");
    submit.disabled = true;
    try {
      if (phoneMode) {
        const phone = phoneInput.value.trim();
        if (!phone) throw new Error("Enter your phone number.");
        const result = await auth.phoneNumber.sendOtp({ phoneNumber: phone });
        if (result?.error) throw new Error(result.error.message || "Unable to send code");
        beginOtp("phone", "Enter the code texted to " + phone + ".");
      } else {
        const email = emailInput.value.trim();
        const password = passwordInput.value;
        if (!email || !password) throw new Error("Enter your email and password.");
        const result = await auth.signIn.email({ email, password });
        if (result?.error) {
          const code = result.error.code || "";
          if (code.includes("EMAIL_NOT_VERIFIED") || /not verified/i.test(result.error.message || "")) {
            await auth.emailOtp.sendVerificationOtp({ email, type: "email-verification" });
            beginOtp("email", "Your email is not verified yet. We sent a new verification code to " + email + ".");
          } else {
            throw new Error(result.error.message || "Unable to sign in");
          }
        } else {
          location.assign(completeURL().href);
        }
      }
    } catch (error) {
      say(error.message || "Something went wrong.", true);
    } finally {
      submit.disabled = false;
    }
  });

  signupForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    const submit = $("signup-submit");
    submit.disabled = true;
    const name = $("signup-name").value.trim();
    const email = $("signup-email").value.trim();
    const phone = $("signup-phone").value.trim();
    const password = $("signup-password").value;
    try {
      if (!password) {
        const result = await auth.signIn.magicLink({ email, name, callbackURL: completeURL().href });
        if (result?.error) throw new Error(result.error.message || "Unable to create account");
        show(main, false);
        say("Account started. Check your email for a sign-in link to finish.");
        return;
      }
      const payload = { email, password, name };
      if (phone) payload.phoneNumber = phone;
      const result = await auth.signUp.email(payload);
      if (result?.error) throw new Error(result.error.message || "Unable to create account");
      emailInput.value = email;
      beginOtp("email", "Check your email for a verification code.");
    } catch (error) {
      say(error.message || "Unable to create account.", true);
    } finally {
      submit.disabled = false;
    }
  });

  otpForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    const submit = $("otp-submit");
    submit.disabled = true;
    try {
      const otp = $("otp").value.trim();
      const result = otpContext === "phone"
        ? await auth.phoneNumber.verify({ phoneNumber: phoneInput.value.trim(), code: otp })
        : await auth.emailOtp.verifyEmail({ email: emailInput.value.trim(), otp });
      if (result?.error) throw new Error(result.error.message || "Unable to verify code");
      location.assign(completeURL().href);
    } catch (error) {
      say(error.message || "Unable to verify code.", true);
      submit.disabled = false;
    }
  });

  $("otp-resend").addEventListener("click", async () => {
    const result = otpContext === "phone"
      ? await auth.phoneNumber.sendOtp({ phoneNumber: phoneInput.value.trim() })
      : await auth.emailOtp.sendVerificationOtp({ email: emailInput.value.trim(), type: "email-verification" });
    say(result?.error ? (result.error.message || "Unable to resend code.") : "Code resent.", Boolean(result?.error));
  });

  $("magic").addEventListener("click", async () => {
    const email = emailInput.value.trim();
    if (!email) { say("Enter your email first.", true); emailInput.focus(); return; }
    say("Sending sign-in link...");
    const result = await auth.signIn.magicLink({ email, callbackURL: completeURL().href });
    say(result?.error ? (result.error.message || "Unable to send link.") : "Check your email for a sign-in link.", Boolean(result?.error));
  });

  $("forgot").addEventListener("click", async () => {
    const email = emailInput.value.trim();
    if (!email) { say("Enter your email first.", true); emailInput.focus(); return; }
    say("Sending reset link...");
    const redirectTo = new URL("/auth/login", location.origin).href;
    const result = await auth.requestPasswordReset({ email, redirectTo });
    say(result?.error ? (result.error.message || "Unable to send reset link.") : "If that email has an account, a reset link is on its way.", Boolean(result?.error));
  });

  const resetToken = params.get("token");
  if (resetToken) {
    show(main, false);
    show(resetForm, true);
    say("Enter a new password to finish resetting your account.");
  }
  resetForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    const submit = $("reset-submit");
    submit.disabled = true;
    try {
      const result = await auth.resetPassword({ newPassword: $("new-password").value, token: resetToken });
      if (result?.error) throw new Error(result.error.message || "Unable to reset password");
      show(resetForm, false);
      show(main, true);
      setMode(false);
      say("Password reset. Sign in with your new password.");
      history.replaceState(null, "", "/auth/login?return_to=" + encodeURIComponent(returnTo));
    } catch (error) {
      say(error.message || "Unable to reset password.", true);
      submit.disabled = false;
    }
  });
} else {
  try {
    const sessionResult = await auth.getSession();
    if (sessionResult.error) throw new Error(sessionResult.error.message || "Unable to establish Neon session");
    let token = sessionResult.data?.session?.access_token;
    if (!token) {
      const tokenResponse = await fetch("/api/auth/token", { credentials: "same-origin" });
      const tokenResult = await tokenResponse.json();
      if (!tokenResponse.ok) throw new Error(tokenResult.message || "Unable to retrieve access token");
      token = tokenResult.token;
    }
    if (!token) throw new Error("No access token returned");
    const response = await fetch("/auth/callback", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ access_token: token, return_to: returnTo })
    });
    const body = await response.json();
    if (!response.ok) throw new Error(body.message || "Gateway sign-in failed");
    location.replace(body.redirect_to || "/");
  } catch (error) {
    say(error.message || "Unable to complete sign-in.", true);
  }
}
