import { createAuthClient } from "https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth";
const auth = createAuthClient(new URL("/api/auth", location.origin).href, { fetchOptions: { credentials: "include" } });
const statusEl = document.getElementById("status");
const say = (message, isError) => {
  statusEl.textContent = message;
  statusEl.classList.toggle("error", Boolean(isError));
};
// The layout's dropdown links straight to /auth/logout, so this button only
// exists on pages that render one of their own.
document.getElementById("logout")?.addEventListener("click", () => {
  location.assign("/auth/logout");
});
document.getElementById("profile-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  try {
    const name = document.getElementById("name").value.trim();
    const result = await auth.updateUser({ name });
    if (result?.error) throw new Error(result.error.message || "Unable to update your name.");
    say("Profile updated successfully.");
  } catch (error) {
    say(error.message || "Unable to update your name.", true);
  }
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
