import { randomUUID } from "node:crypto";
import { readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { setTimeout as wait } from "node:timers/promises";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";

const tokenFile = "antigravity-oauth-token";

function token(bytes) {
  let value;
  try { value = JSON.parse(bytes).token; } catch { /* Keep private token bytes out of diagnostics. */ }
  if (typeof value?.access_token !== "string" || !value.access_token)
    throw new Error("Invalid Antigravity Google login");
  return value;
}

function replace(file, bytes) {
  const staging = file + "." + randomUUID();
  writeFileSync(staging, bytes, { mode: 0o600, flag: "wx" });
  try { renameSync(staging, file); }
  catch (error) { unlinkSync(staging); throw error; }
}

// Each native process has its own conversation directory. Serialize only the
// account-file comparison and atomic replacement. SQLite releases this local
// file lock if a worker dies. It stores no credential or conversation data.
export function googleLogin(profile, native) {
  const account = path.join(profile, tokenFile), local = path.join(native, tokenFile);
  const lock = new DatabaseSync(path.join(profile, "login-lock.sqlite"));
  lock.exec("PRAGMA busy_timeout=5000");
  let baseline;
  // A native process can still hold a superseded refresh token in memory.
  const retired = new Set();
  function sync() {
    lock.exec("BEGIN IMMEDIATE");
    try {
      const current = readFileSync(account);
      if (!baseline) {
        token(current);
        replace(local, current);
        baseline = current;
        return;
      }
      let candidate = readFileSync(local);
      if (current.equals(candidate)) { baseline = current; return; }
      const original = candidate;
      let publish = !candidate.equals(baseline);
      if (publish) {
        const next = token(candidate), latest = token(current);
        if (!next.refresh_token && latest.refresh_token) {
          // OAuth renewals can return only an access token. Retain the refresh
          // credential of the same lineage and preserve all native fields.
          if (token(baseline).refresh_token !== latest.refresh_token) publish = false;
          const document = JSON.parse(candidate);
          document.token.refresh_token = latest.refresh_token;
          candidate = Buffer.from(JSON.stringify(document));
        } else if (retired.has(next.refresh_token)) publish = false;
        if (Date.parse(next.expiry) < Date.parse(latest.expiry)) publish = false;
        if (!baseline.equals(current)) {
          // A competing worker may already have rotated the refresh token.
          // An access-token renewal from the old lineage must never undo it.
          const old = token(baseline);
          const staleRefresh = latest.refresh_token !== old.refresh_token && next.refresh_token === old.refresh_token;
          publish = publish && !staleRefresh && Date.parse(next.expiry) > Date.parse(latest.expiry);
        }
      }
      const winner = publish ? candidate : current;
      const previous = token(baseline).refresh_token;
      if (previous && previous !== token(winner).refresh_token) retired.add(previous);
      replace(publish ? account : local, winner);
      if (publish && !candidate.equals(original)) replace(local, winner);
      baseline = winner;
    } finally {
      lock.exec("ROLLBACK");
    }
  }
  try { sync(); } catch (error) { lock.close(); throw error; }
  // Native refreshes are independent of turn completion. Publish early so a
  // new worker or one waiting on a user question sees the renewed login.
  const timer = setInterval(() => { try { sync(); } catch { /* The final synchronous check reports persistent errors. */ } }, 1000);
  timer.unref();
  return {
    sync,
    async refreshExpired(refresh) {
      const due = () => Date.parse(token(baseline).expiry) <= Date.now() + 10_000;
      if (!due()) return;
      // Hold a separate OS-released lock only during native renewal. Active
      // turns still sync with the account-file lock while this call is in flight.
      const gate = new DatabaseSync(path.join(profile, "refresh-lock.sqlite"));
      const deadline = Date.now() + 27_000;
      try {
        for (;;) {
          try { gate.exec("BEGIN IMMEDIATE"); break; }
          catch (error) {
            if (error.errcode !== 5 || Date.now() >= deadline) throw new Error("Google login refresh is busy");
            await wait(100);
          }
        }
        sync();
        if (!due()) return;
        const value = await refresh();
        sync();
        return value;
      } finally { gate.close(); }
    },
    close() { clearInterval(timer); try { sync(); } finally { lock.close(); } },
  };
}
