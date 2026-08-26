package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/proxy"
	"fly-auth/internal/registry"
	"github.com/golang-jwt/jwt/v5"
)

type App struct {
	cfg      *config.Config
	verifier auth.Verifier
	registry registry.Store
	keys     apikey.Store
	logger   *slog.Logger
}

// headerAPIKey carries a gateway API key on requests from machine clients. It
// is consumed at the gateway and never forwarded upstream.
const headerAPIKey = "X-API-Key"

const authPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Title}}</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:36rem;margin:12vh auto;padding:0 1rem;color:#18212f}
    button{font:inherit;padding:.75rem 1rem;cursor:pointer}
    button.link{background:none;border:none;color:#0b5bd3;padding:.25rem 0;text-decoration:underline}
    input{width:100%;box-sizing:border-box;font:inherit;padding:.5rem;margin-top:.25rem}
    label{display:block;margin-top:1rem;font-weight:600}
    .hint{font-weight:400;color:#526174;font-size:.9rem}
    hr{border:none;border-top:1px solid #d5dde6;margin:1.5rem 0}
    #status{margin-top:1rem;color:#526174}
    #status.error{color:#b3261e}
    .social{display:flex;flex-direction:column;gap:.5rem}
    .tabs{display:flex;gap:.5rem;margin-bottom:.25rem}
    .tabs button{flex:1;border:1px solid #d5dde6;background:#f4f7fa}
    .tabs button.active{background:#0b5bd3;border-color:#0b5bd3;color:#fff}
    .primary{margin-top:1.25rem;width:100%}
    .alt{margin-top:.75rem}
  </style>
</head>
<body>
  <h1>{{.Title}}</h1>
  {{if .Login}}
  <div id="main">
    <div class="social">
      <button id="google" type="button">Continue with Google</button>
      <button id="github" type="button">Continue with GitHub</button>
    </div>
    <hr>
    <div class="tabs">
      <button id="tab-signin" type="button" class="active">Sign in</button>
      <button id="tab-signup" type="button">Create account</button>
    </div>
    <form id="signin-form">
      <div id="signin-identifier">
        <label>Email
          <input id="email" type="email" autocomplete="email">
        </label>
        <label>Password
          <input id="password" type="password" autocomplete="current-password" minlength="8">
        </label>
      </div>
      <label id="phone-row" hidden>Phone number
        <input id="phone" type="tel" autocomplete="tel" placeholder="+15555550123">
      </label>
      <button id="signin-submit" class="primary" type="submit">Sign in</button>
    </form>
    <div class="alt" id="alt-magic"><button id="magic" type="button" class="link">Email me a sign-in link instead</button></div>
    <div class="alt" id="alt-phone"><button id="phone-mode" type="button" class="link">Use a phone code instead</button></div>
    <div class="alt"><button id="forgot" type="button" class="link">Forgot password?</button></div>
    <form id="signup-form" hidden>
      <label>Name
        <input id="signup-name" type="text" autocomplete="name" required>
      </label>
      <label>Email
        <input id="signup-email" type="email" autocomplete="email" required>
      </label>
      <label>Phone <span class="hint">(optional, enables sign-in by text message code)</span>
        <input id="signup-phone" type="tel" autocomplete="tel" placeholder="+15555550123">
      </label>
      <label>Password <span class="hint">(optional - you can always sign in with an email link instead)</span>
        <input id="signup-password" type="password" autocomplete="new-password" minlength="8">
      </label>
      <button id="signup-submit" class="primary" type="submit">Create account</button>
    </form>
  </div>
  <form id="otp-form" hidden>
    <p id="otp-prompt">Enter the verification code sent to you.</p>
    <label>Code
      <input id="otp" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]*" required>
    </label>
    <button id="otp-submit" class="primary" type="submit">Verify</button>
    <button id="otp-resend" type="button" class="link">Resend code</button>
  </form>
  <form id="reset-form" hidden>
    <p>Choose a new password for your account.</p>
    <label>New password
      <input id="new-password" type="password" autocomplete="new-password" required minlength="8">
    </label>
    <button id="reset-submit" class="primary" type="submit">Reset password</button>
  </form>
  <p id="status"></p>
  {{else}}<p id="status">Completing sign-in...</p>{{end}}
  <script type="module" src="/auth/client.js"></script>
</body>
</html>`

const dashboardPage = `{{define "dashboard"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>Sprite apps</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:52rem;margin:6vh auto;padding:0 1rem;color:#18212f}
    table{border-collapse:collapse;width:100%;margin-top:1rem}
    th,td{border:1px solid #d5dde6;padding:.5rem .75rem;text-align:left;font-size:.95rem}
    a{color:#0b5bd3}
    form{display:inline}
    button{font:inherit;padding:.35rem .75rem;cursor:pointer}
    .muted{color:#526174}
    .top{display:flex;justify-content:space-between;align-items:baseline}
  </style>
</head>
<body>
  <div class="top">
    <h1>Sprite apps</h1>
    <div><span class="muted">{{.Email}}</span> · <a href="/dashboard/new">Add app</a> · <a href="/account/keys">API keys</a> · <a href="/auth/logout">Sign out</a></div>
  </div>
  {{if .Apps}}
  <table>
    <tr><th>Name</th><th>Upstream</th><th>Allowed emails</th><th></th></tr>
    {{range .Apps}}
    <tr>
      <td><a href="https://{{.Name}}.{{$.Domain}}">{{.Name}}</a></td>
      <td>{{.UpstreamURL}}</td>
      <td>{{join .AllowedEmails ", "}}</td>
      <td>
        <a href="/dashboard/apps/{{.Name}}/edit">Edit</a>
        <form method="post" action="/dashboard/apps/{{.Name}}/delete" onsubmit="return confirm('Delete app {{.Name}}? The sprite itself is not destroyed.')">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <button type="submit">Delete</button>
        </form>
      </td>
    </tr>
    {{end}}
  </table>
  {{else}}<p class="muted">No apps registered yet.</p>{{end}}
</body>
</html>{{end}}`

const appFormPage = `{{define "appForm"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Title}}</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:36rem;margin:8vh auto;padding:0 1rem;color:#18212f}
    label{display:block;margin-top:1rem;font-weight:600}
    input{width:100%;box-sizing:border-box;font:inherit;padding:.5rem;margin-top:.25rem}
    button{margin-top:1.25rem;font:inherit;padding:.6rem 1rem;cursor:pointer}
    .error{color:#b3261e;margin-top:1rem}
    .hint{font-weight:400;color:#526174;font-size:.9rem}
  </style>
</head>
<body>
  <h1>{{.Title}}</h1>
  {{if .Error}}<p class="error">{{.Error}}</p>{{end}}
  <form method="post">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <label>Name <span class="hint">(subdomain label; lowercase letters, digits, hyphens)</span>
      <input name="name" value="{{.App.Name}}" {{if .Editing}}readonly{{end}} required pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?">
    </label>
    <label>Upstream URL <span class="hint">(leave blank to derive https://&lt;name&gt;-{{.OrgID}}.sprites.app)</span>
      <input name="upstream_url" value="{{.App.UpstreamURL}}" placeholder="https://name-{{.OrgID}}.sprites.app">
    </label>
    <label>Allowed emails <span class="hint">(comma-separated)</span>
      <input name="allowed_emails" value="{{join .App.AllowedEmails ", "}}">
    </label>
    <button type="submit">Save</button>
  </form>
</body>
</html>{{end}}`

const accountPage = `{{define "account"}}<!doctype html>
<html lang="en">
<head>
	<meta charset="utf-8">
	<meta name="viewport" content="width=device-width,initial-scale=1">
	<title>Account</title>
	<style>
	  body{font:16px system-ui,sans-serif;max-width:42rem;margin:6vh auto;padding:0 1rem;color:#18212f}
	  form{margin-top:1.5rem;padding:1rem;border:1px solid #d5dde6;border-radius:.5rem;background:#f8fafc}
	  label{display:block;margin-top:1rem;font-weight:600}
	  input{width:100%;box-sizing:border-box;font:inherit;padding:.6rem;margin-top:.25rem}
	  button{font:inherit;padding:.65rem 1rem;cursor:pointer}
	  .top{display:flex;justify-content:space-between;align-items:baseline;gap:1rem}
	  .muted{color:#526174}
	  .status{margin-top:1rem;color:#526174}
	  .status.error{color:#b3261e}
	  .row{display:flex;gap:.75rem;align-items:center;flex-wrap:wrap}
	  .link{background:none;border:none;color:#0b5bd3;padding:0;text-decoration:underline;cursor:pointer}
	  .primary{margin-top:1rem}
	</style>
</head>
<body>
	<div class="top">
	  <h1>Account</h1>
	  <div class="row"><span class="muted">{{.Email}}</span><a href="/account/keys">API keys</a><button id="logout" class="link" type="button">Log out</button></div>
	</div>
	<form id="password-form">
	  <h2>Update password</h2>
	  <label>Current password
	    <input id="current-password" type="password" autocomplete="current-password" required>
	  </label>
	  <label>New password
	    <input id="new-password" type="password" autocomplete="new-password" required minlength="8">
	  </label>
	  <label>Confirm new password
	    <input id="confirm-password" type="password" autocomplete="new-password" required minlength="8">
	  </label>
	  <button class="primary" type="submit">Update password</button>
	</form>
	<form id="phone-form">
	  <h2>Update phone number</h2>
	  <label>Phone number
	    <input id="phone" type="tel" autocomplete="tel" placeholder="+15555550123" value="{{.Phone}}">
	  </label>
	  <button class="primary" type="submit">Save phone number</button>
	</form>
	<p id="status" class="status"></p>
	<script type="module">
	  import { createAuthClient } from "https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth";
	  const auth = createAuthClient(new URL("/api/auth", location.origin).href, { fetchOptions: { credentials: "include" } });
	  const statusEl = document.getElementById("status");
	  const say = (message, isError) => {
	    statusEl.textContent = message;
	    statusEl.classList.toggle("error", Boolean(isError));
	  };
	  document.getElementById("logout").addEventListener("click", () => {
	    location.assign("/auth/logout");
	  });
	  document.getElementById("password-form").addEventListener("submit", async (event) => {
	    event.preventDefault();
	    const currentPassword = document.getElementById("current-password").value;
	    const newPassword = document.getElementById("new-password").value;
	    const confirmPassword = document.getElementById("confirm-password").value;
	    if (newPassword !== confirmPassword) {
	      say("New passwords do not match.", true);
	      return;
	    }
	    try {
	      const result = await auth.changePassword({ currentPassword, newPassword });
	      if (result?.error) throw new Error(result.error.message || "Unable to update password.");
	      event.target.reset();
	      say("Password updated successfully.");
	    } catch (error) {
	      say(error.message || "Unable to update password.", true);
	    }
	  });
	  document.getElementById("phone-form").addEventListener("submit", async (event) => {
	    event.preventDefault();
	    try {
	      const phone = document.getElementById("phone").value.trim();
	      const result = await auth.updateUser({ phoneNumber: phone });
	      if (result?.error) throw new Error(result.error.message || "Unable to update phone number.");
	      say("Phone number updated successfully.");
	    } catch (error) {
	      say(error.message || "Unable to update phone number.", true);
	    }
	  });
	</script>
</body>
</html>{{end}}`

const apiKeysPage = `{{define "apiKeys"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>API keys</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:52rem;margin:6vh auto;padding:0 1rem;color:#18212f}
    table{border-collapse:collapse;width:100%;margin-top:.5rem}
    th,td{border:1px solid #d5dde6;padding:.5rem .75rem;text-align:left;font-size:.95rem}
    a{color:#0b5bd3}
    form.inline{display:inline}
    button{font:inherit;padding:.35rem .75rem;cursor:pointer}
    label{display:block;margin-top:1rem;font-weight:600}
    input,select{width:100%;box-sizing:border-box;font:inherit;padding:.5rem;margin-top:.25rem}
    .muted{color:#526174}
    .top{display:flex;justify-content:space-between;align-items:baseline;gap:1rem}
    .hint{font-weight:400;color:#526174;font-size:.9rem}
    .error{color:#b3261e;margin-top:1rem}
    .new{margin-top:1.5rem;padding:1rem;border:2px solid #0b5bd3;border-radius:.5rem;background:#f4f8ff}
    .new code{display:block;margin-top:.5rem;padding:.6rem;background:#fff;border:1px solid #d5dde6;
      border-radius:.25rem;font-size:.95rem;word-break:break-all}
    .create{margin-top:2rem;padding:1rem;border:1px solid #d5dde6;border-radius:.5rem;background:#f8fafc}
    mono{font-family:ui-monospace,monospace}
  </style>
</head>
<body>
  <div class="top">
    <h1>API keys</h1>
    <div><span class="muted">{{.Email}}</span> · <a href="/">Home</a> · <a href="/auth/logout">Sign out</a></div>
  </div>
  <p class="muted">Send a key as the <code>X-API-Key</code> header to reach an app without a browser sign-in.
    Each key works for one app only, and stops working if you lose access to that app.</p>
  {{if .Error}}<p class="error">{{.Error}}</p>{{end}}
  {{if .NewKey}}
  <div class="new">
    <strong>Copy this key now — it will not be shown again.</strong>
    <code>{{.NewKey}}</code>
  </div>
  {{end}}
  {{if .Keys}}
  <table>
    <tr><th>App</th><th>Label</th><th>ID</th><th>Created</th><th>Expires</th><th></th></tr>
    {{range .Keys}}
    <tr>
      <td>{{.AppName}}</td>
      <td>{{if .Label}}{{.Label}}{{else}}<span class="muted">—</span>{{end}}</td>
      <td><span class="muted">{{.ID}}</span></td>
      <td>{{fmtdate .CreatedAt}}</td>
      <td>{{if .ExpiresAt}}{{fmtdate .ExpiresAt}}{{else}}<span class="muted">never</span>{{end}}</td>
      <td>
        <form class="inline" method="post" action="/account/keys/{{.ID}}/revoke" onsubmit="return confirm('Revoke this key? Clients using it will stop working.')">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <button type="submit">Revoke</button>
        </form>
      </td>
    </tr>
    {{end}}
  </table>
  {{else}}<p class="muted">No API keys yet.</p>{{end}}
  {{if .Apps}}
  <form class="create" method="post" action="/account/keys">
    <h2>Create a key</h2>
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <label>App
      <select name="app" required>
        {{range .Apps}}<option value="{{.Name}}">{{.Name}}</option>{{end}}
      </select>
    </label>
    <label>Label <span class="hint">(optional; helps you tell keys apart)</span>
      <input name="label" maxlength="100" placeholder="ci-deploy">
    </label>
    <label>Expires
      <select name="expires_in_days">
        <option value="30">30 days</option>
        <option value="90" selected>90 days</option>
        <option value="365">365 days</option>
        <option value="0">Never</option>
      </select>
    </label>
    <button type="submit">Create key</button>
  </form>
  {{else}}<p class="muted">You do not have access to any apps yet, so there is nothing to create a key for.</p>{{end}}
</body>
</html>{{end}}`

var pageTemplates = template.Must(template.New("pages").Funcs(template.FuncMap{
	"join": strings.Join,
	"fmtdate": func(t any) string {
		switch v := t.(type) {
		case time.Time:
			return v.Format("2006-01-02")
		case *time.Time:
			if v == nil {
				return ""
			}
			return v.Format("2006-01-02")
		}
		return ""
	},
}).Parse(dashboardPage + "\n" + accountPage + "\n" + appFormPage + "\n" + apiKeysPage))

var authTemplate = template.Must(template.New("auth").Parse(authPage))

func New(cfg *config.Config, verifier auth.Verifier, store registry.Store, keys apikey.Store) http.Handler {
	app := &App{
		cfg:      cfg,
		verifier: verifier,
		registry: store,
		keys:     keys,
		logger:   slog.Default(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cfg.HealthPath, app.handleHealth)
	mux.HandleFunc("/api/auth/", app.handleAuthProxy)
	mux.HandleFunc("/auth/login", app.handleLogin)
	mux.HandleFunc("/auth/complete", app.handleComplete)
	mux.HandleFunc("/auth/client.js", app.handleAuthClient)
	mux.HandleFunc("/auth/callback", app.handleCallback)
	mux.HandleFunc("/auth/logout", app.handleLogout)
	mux.HandleFunc("/dashboard", app.handleDashboard)
	mux.HandleFunc("/dashboard/new", app.handleAppNew)
	mux.HandleFunc("/dashboard/apps/{name}/edit", app.handleAppEdit)
	mux.HandleFunc("POST /dashboard/apps/{name}/delete", app.handleAppDelete)
	mux.HandleFunc("/account/keys", app.handleAPIKeys)
	mux.HandleFunc("POST /account/keys/{id}/revoke", app.handleAPIKeyRevoke)
	mux.HandleFunc("/", app.handleRoot)
	return mux
}

func (a *App) handleLogin(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "Sign in", true)
}

func (a *App) handleComplete(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "Completing sign-in", false)
}

func (a *App) writeAuthPage(w http.ResponseWriter, title string, login bool) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://esm.sh; connect-src 'self' "+a.cfg.AuthBaseURL.Scheme+"://"+a.cfg.AuthBaseURL.Host+"; style-src 'unsafe-inline'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := authTemplate.Execute(w, struct {
		Title string
		Login bool
	}{Title: title, Login: login}); err != nil {
		a.logger.Error("render auth page", "err", err)
	}
}

func (a *App) handleAuthClient(w http.ResponseWriter, _ *http.Request) {
	script := `import { createAuthClient } from "https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth";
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
`
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(script))
}

func (a *App) handleAuthProxy(w http.ResponseWriter, r *http.Request) {
	target := a.cfg.AuthBaseURL
	reverse := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = strings.TrimRight(target.Path, "/") + strings.TrimPrefix(req.URL.Path, "/api/auth")
			req.Host = target.Host
			stripCookie(req, a.cfg.SessionCookieName)
			proxy.StripSpoofableIdentityHeaders(req.Header, []string{
				headerAPIKey,
				http.CanonicalHeaderKey(a.cfg.HeaderUserEmail),
				http.CanonicalHeaderKey(a.cfg.HeaderUserID),
				http.CanonicalHeaderKey(a.cfg.HeaderUserName),
				"X-Forwarded-User",
				"X-Auth-Request-User",
				"X-Auth-Request-Email",
			})
		},
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("auth proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "auth_bad_gateway", "authentication service request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

func (a *App) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    "",
		Path:     "/",
		Domain:   a.cfg.SessionCookieDomain,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
	})

	target := *a.cfg.AuthBaseURL
	target.Path = strings.TrimRight(target.Path, "/") + "/sign-out"
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), strings.NewReader("{}"))
	if err != nil {
		a.logger.Error("create auth logout request", "err", err)
		writeError(w, http.StatusInternalServerError, "logout_failed", "unable to end authentication session")
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", a.cfg.BaseURL.String())
	for _, cookie := range r.Cookies() {
		if cookie.Name != a.cfg.SessionCookieName {
			request.AddCookie(cookie)
		}
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		a.logger.Error("auth logout request failed", "err", err)
		writeError(w, http.StatusBadGateway, "logout_failed", "authentication service request failed")
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		a.logger.Error("auth logout rejected", "status", response.StatusCode)
		writeError(w, http.StatusBadGateway, "logout_failed", "unable to end authentication session")
		return
	}
	for _, cookie := range response.Header.Values("Set-Cookie") {
		w.Header().Add("Set-Cookie", cookie)
	}
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusFound)
}

func stripCookie(r *http.Request, name string) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, cookie := range cookies {
		if cookie.Name != name {
			r.AddCookie(cookie)
		}
	}
}

func (a *App) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST is required")
		return
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || !sameOrigin(a.cfg.BaseURL, origin) {
		writeError(w, http.StatusForbidden, "invalid_origin", "request origin is not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var request struct {
		AccessToken string `json:"access_token"`
		ReturnTo    string `json:"return_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "valid JSON body is required")
		return
	}
	if request.AccessToken == "" {
		writeError(w, http.StatusBadRequest, "missing_access_token", "access_token is required")
		return
	}
	claims, err := a.verifier.VerifyAccessToken(r.Context(), request.AccessToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid_token", "unable to verify access token")
		return
	}
	if !a.isKnownUser(claims.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed")
		return
	}
	expiresAt := expiresAtOrDefault(claims.ExpiresAt)
	sessionLimit := time.Now().Add(a.cfg.SessionTTL)
	if expiresAt.After(sessionLimit) {
		expiresAt = sessionLimit
	}
	if !expiresAt.After(time.Now()) {
		writeError(w, http.StatusUnauthorized, "expired_token", "access token is expired")
		return
	}
	session := auth.Session{
		AccessToken: request.AccessToken,
		Email:       claims.Email,
		UserID:      claims.Subject,
		UserName:    claims.Name,
		ExpiresAt:   expiresAt,
	}
	encoded, err := auth.EncodeSession(session, a.cfg.SessionSecret)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session_encoding_failed", "unable to persist session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    encoded,
		Path:     "/",
		Domain:   a.cfg.SessionCookieDomain,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(time.Until(expiresAt).Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"redirect_to": a.safeRedirectTarget(request.ReturnTo)})
}

// handleRoot serves the admin dashboard on the base domain and proxies
// app subdomains to their registered sprite upstreams.
func (a *App) handleRoot(w http.ResponseWriter, r *http.Request) {
	if a.cfg.IsBaseHost(r.Host) {
		session, err := a.requireSession(r)
		if err != nil {
			login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
			http.Redirect(w, r, login, http.StatusFound)
			return
		}
		if a.isAdmin(session.Email) {
			a.handleDashboard(w, r)
			return
		}
		a.handleAccount(w, r)
		return
	}
	a.handleProxy(w, r)
}

func (a *App) handleProxy(w http.ResponseWriter, r *http.Request) {
	label, ok := config.AppLabelFromHost(a.cfg.SpriteDomain, r.Host)
	if !ok || registry.IsReservedName(label) {
		writeError(w, http.StatusNotFound, "route_not_found", "no app registered for this host")
		return
	}
	appEntry, err := a.registry.Get(r.Context(), label)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			a.logger.Error("registry lookup failed", "app", label, "err", err)
			writeError(w, http.StatusBadGateway, "registry_error", "unable to resolve app")
			return
		}
		writeError(w, http.StatusNotFound, "route_not_found", "no app registered for this host")
		return
	}

	// An API key identifies a machine client, so a failure must be a JSON 401
	// rather than a redirect to an HTML login page. Never fall through to the
	// cookie path: a presented key is a deliberate authentication attempt.
	var session *auth.Session
	if presented := r.Header.Get(headerAPIKey); presented != "" {
		session, err = a.authenticateAPIKey(r.Context(), presented, label)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "API key is invalid, expired, or not valid for this app")
			return
		}
	} else {
		session, err = a.requireSession(r)
		if err != nil {
			login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
			http.Redirect(w, r, login, http.StatusFound)
			return
		}
	}
	// Runs for keys too: this is what keeps a key no more powerful than its
	// owner, so removing them from allowed_emails revokes their keys as well.
	if !appEntry.Allows(session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed to access this app")
		return
	}

	target, err := url.Parse(appEntry.UpstreamURL)
	if err != nil {
		a.logger.Error("invalid registered upstream", "app", label, "err", err)
		writeError(w, http.StatusBadGateway, "bad_upstream", "registered upstream is invalid")
		return
	}
	director := func(req *http.Request) {
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		req.Host = target.Host
		req.URL.Path = strings.TrimRight(target.Path, "/") + req.URL.Path
		protected := []string{
			"Authorization",
			headerAPIKey,
			http.CanonicalHeaderKey(a.cfg.HeaderUserEmail),
			http.CanonicalHeaderKey(a.cfg.HeaderUserID),
			http.CanonicalHeaderKey(a.cfg.HeaderUserName),
			"X-Forwarded-User",
			"X-Auth-Request-User",
			"X-Auth-Request-Email",
		}
		proxy.StripSpoofableIdentityHeaders(req.Header, protected)
		req.Header.Del("Cookie")
		req.Header.Set(a.cfg.HeaderUserEmail, session.Email)
		req.Header.Set(a.cfg.HeaderUserID, session.UserID)
		req.Header.Set(a.cfg.HeaderUserName, session.UserName)
		if config.IsSpriteUpstream(target) {
			req.Header.Set("Authorization", "Bearer "+a.cfg.SpriteToken)
		}
	}

	reverse := &httputil.ReverseProxy{
		Director:  director,
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "bad_gateway", "upstream request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

func (a *App) requireSession(r *http.Request) (*auth.Session, error) {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		return nil, err
	}
	session, err := auth.DecodeSession(cookie.Value, a.cfg.SessionSecret)
	if err != nil {
		return nil, err
	}
	if time.Now().After(session.ExpiresAt) {
		return nil, errors.New("session expired")
	}
	if a.verifier != nil {
		claims, err := a.verifier.VerifyAccessToken(r.Context(), session.AccessToken)
		if err != nil {
			return nil, err
		}
		if claims != nil {
			if claims.Email != "" {
				session.Email = claims.Email
			}
			if claims.Subject != "" {
				session.UserID = claims.Subject
			}
			if claims.Name != "" {
				session.UserName = claims.Name
			}
		}
		if session.Email == "" || session.UserID == "" {
			return nil, errors.New("verified session missing required identity claims")
		}
	}
	return &session, nil
}

// authenticateAPIKey verifies a presented key and returns the identity it was
// minted for, so the proxy path downstream is identical to a cookie session.
// Errors are deliberately undifferentiated: the caller reports a single
// generic 401 so key ids are not enumerable.
func (a *App) authenticateAPIKey(ctx context.Context, presented, appLabel string) (*auth.Session, error) {
	if a.keys == nil {
		return nil, errors.New("api keys are not configured")
	}
	id, secret, ok := apikey.Parse(presented)
	if !ok {
		return nil, errors.New("malformed api key")
	}
	key, err := a.keys.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !key.Matches(secret) {
		// Log the id, never the secret.
		a.logger.Warn("api key secret mismatch", "key_id", id)
		return nil, errors.New("api key secret mismatch")
	}
	if key.Expired(time.Now()) {
		return nil, errors.New("api key expired")
	}
	if key.AppName != appLabel {
		return nil, errors.New("api key is not valid for this app")
	}
	return &auth.Session{
		Email:    key.UserEmail,
		UserID:   key.UserID,
		UserName: key.UserName,
	}, nil
}

// isKnownUser gates sign-in: a user must be an admin or hold at least one
// app grant to establish a session at all.
func (a *App) isKnownUser(email string) bool {
	if a.isAdmin(email) {
		return true
	}
	apps, err := a.registry.List(context.Background())
	if err != nil {
		a.logger.Error("registry list failed during sign-in", "err", err)
		return false
	}
	for _, entry := range apps {
		if entry.Allows(email) {
			return true
		}
	}
	return false
}

func (a *App) isAdmin(email string) bool {
	_, ok := a.cfg.AdminEmails[strings.ToLower(email)]
	return ok
}

// absoluteRequestURL rebuilds the full URL of the inbound request, preserving
// the app subdomain so login can return the browser to it.
func absoluteRequestURL(cfg *config.Config, r *http.Request) string {
	u := *cfg.BaseURL
	u.Host = r.Host
	u.Path = r.URL.Path
	u.RawQuery = r.URL.RawQuery
	return u.String()
}

// safeRedirectTarget allows same-origin paths and absolute URLs within the
// sprite domain (so users land back on the app subdomain they came from).
func (a *App) safeRedirectTarget(candidate string) string {
	if candidate == "" {
		return "/"
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "/"
	}
	if u.IsAbs() {
		if strings.EqualFold(u.Scheme, a.cfg.BaseURL.Scheme) && a.cfg.HostWithinSpriteDomain(u.Host) {
			return u.String()
		}
		return "/"
	}
	if strings.HasPrefix(candidate, "//") || !strings.HasPrefix(candidate, "/") || strings.Contains(u.Path, "\\") {
		return "/"
	}
	return candidate
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func expiresAtOrDefault(exp *jwt.NumericDate) time.Time {
	if exp == nil {
		return time.Now().Add(8 * time.Hour)
	}
	return exp.Time
}

// csrfToken is a stateless CSRF token bound to the caller's session cookie.
func (a *App) csrfToken(sessionCookieValue string) string {
	mac := hmac.New(sha256.New, []byte(a.cfg.SessionSecret))
	mac.Write([]byte("csrf|" + sessionCookieValue))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *App) csrfValid(r *http.Request) bool {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		return false
	}
	expected := a.csrfToken(cookie.Value)
	return hmac.Equal([]byte(expected), []byte(r.PostFormValue("csrf")))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}
