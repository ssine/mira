import { execFile } from "node:child_process";
import { promisify } from "node:util";

const execute = promisify(execFile);

export function planUsage(report) {
  if (report?.status !== "SUCCESS" || report.command?.name !== "usage" || !Array.isArray(report.command.data?.groups))
    throw new Error("Antigravity did not return plan usage");
  const windows = [], seen = new Set();
  for (const group of report.command.data.groups.slice(0, 16)) {
    if (typeof group?.name !== "string" || !Array.isArray(group.buckets)) continue;
    for (const bucket of group.buckets.slice(0, 32)) {
      if (!/^[\w.-]{1,80}$/.test(typeof bucket?.id === "string" ? bucket.id : "") || seen.has(bucket.id)) continue;
      const fraction = bucket.remaining_fraction, at = Date.parse(bucket.reset_time);
      seen.add(bucket.id);
      windows.push({ id: bucket.id, group: group.name.slice(0, 100), window: String(bucket.window ?? "").slice(0, 32),
        name: String(bucket.name ?? "").slice(0, 100),
        remaining: Number.isFinite(fraction) && fraction >= 0 && fraction <= 1 ? 100 * fraction : null,
        resetsAt: at > 0 ? at : null });
      if (windows.length === 32) return { available: true, windows };
    }
  }
  return { available: windows.length > 0, windows };
}

export async function readPlanUsage(binary, env, cwd) {
  try {
    const { stdout } = await execute(binary, ["usage", "--json"], {
      cwd, env, windowsHide: true, timeout: 25_000, maxBuffer: 1 << 20, killSignal: "SIGKILL",
    });
    return planUsage(JSON.parse(stdout));
  } catch {
    throw new Error("Unable to read Antigravity plan usage from Google");
  }
}
