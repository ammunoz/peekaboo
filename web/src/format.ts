// Formatting helpers. All times are rendered in the browser's local time.

import type { Health, NavServer } from "./api";

const pad2 = (n: number) => String(n).padStart(2, "0");

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

export function fmtClock(ms: number): string {
  if (!ms) return "—";
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

export function fmtHM(ms: number): string {
  if (!ms) return "";
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

export function fmtDate(ms: number): string {
  if (!ms) return "—";
  const d = new Date(ms);
  return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
}

export function fmtDateTime(ms: number): string {
  if (!ms) return "—";
  const d = new Date(ms);
  return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

export function fmtAgo(ms: number, now: number = Date.now()): string {
  if (!ms) return "never";
  const s = Math.max(0, Math.floor((now - ms) / 1000));
  if (s < 12) return "just now";
  if (s < 60) return `${s} s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

// fmtDuration renders a millisecond span in a short human form.
export function fmtDuration(ms: number): string {
  if (!ms || !isFinite(ms) || ms < 0) return "—";
  const sec = Math.floor(ms / 1000);
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) {
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return s ? `${m}m ${pad2(s)}s` : `${m}m`;
  }
  if (sec < 86400) {
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    return m ? `${h}h ${pad2(m)}m` : `${h}h`;
  }
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  return h ? `${d}d ${h}h` : `${d}d`;
}

export function fmtNum(n: number): string {
  if (!isFinite(n)) return "—";
  return Math.round(n).toLocaleString("en-US");
}

export function fmtValue(v: number): string {
  if (!isFinite(v)) return "—";
  if (Number.isInteger(v)) return v.toLocaleString("en-US");
  if (Math.abs(v) >= 1000) return Math.round(v).toLocaleString("en-US");
  return (Math.round(v * 10) / 10).toString();
}

export function fmtBytes(n: number): string {
  if (!isFinite(n) || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i += 1;
  }
  const digits = v >= 100 || i === 0 ? 0 : 1;
  return `${v.toFixed(digits)} ${units[i]}`;
}

export function fmtPct(ratio: number): string {
  if (!isFinite(ratio)) return "—";
  return `${Math.round(ratio * 100)}%`;
}

// shortHash trims a long digest for display without losing its prefix.
export function shortHash(hash: string): string {
  if (!hash) return "—";
  if (hash.length <= 20) return hash;
  return `${hash.slice(0, 15)}…`;
}

export interface HealthMeta {
  label: string;
  tone: "ok" | "warn" | "crit" | "info" | "neutral";
}

const HEALTH: Record<string, HealthMeta> = {
  ok: { label: "Operational", tone: "ok" },
  starting: { label: "Starting", tone: "info" },
  degraded: { label: "Degraded", tone: "warn" },
  unresponsive: { label: "Not responding", tone: "crit" },
  link_down: { label: "Link down", tone: "crit" },
  down: { label: "Down", tone: "crit" },
  unknown: { label: "Unknown", tone: "neutral" },
};

export function healthMeta(health: string): HealthMeta {
  return HEALTH[health] || HEALTH.unknown;
}

const HEALTH_RANK: Record<string, number> = {
  ok: 0,
  unknown: 1,
  starting: 1,
  degraded: 2,
  down: 3,
  link_down: 3,
  unresponsive: 3,
};

export function worstHealth(servers: { health: string }[]): Health {
  let worst = "ok";
  for (const s of servers) {
    if ((HEALTH_RANK[s.health] ?? 1) > (HEALTH_RANK[worst] ?? 0)) {
      worst = s.health;
    }
  }
  return (worst as Health) || "unknown";
}

export function summarizeServers(servers: NavServer[]): { health: Health; label: string } {
  if (servers.length === 0) return { health: "unknown", label: "No servers" };
  const worst = worstHealth(servers);
  if (servers.length === 1) {
    return { health: worst, label: healthMeta(worst).label };
  }
  if (worst === "ok") return { health: "ok", label: "All servers healthy" };
  const healthy = servers.filter((s) => s.health === "ok").length;
  return {
    health: worst,
    label: `${healthMeta(worst).label} · ${healthy}/${servers.length} healthy`,
  };
}

export const ROLE_RANK: Record<string, number> = {
  viewer: 1,
  moderator: 2,
  operator: 3,
  owner: 4,
};

export function effectiveRole(grants: { game_id: string; role: string }[], gameId: string): string {
  let best = "";
  let bestRank = 0;
  for (const g of grants) {
    if (g.game_id !== gameId && g.game_id !== "*") continue;
    const rank = ROLE_RANK[g.role] || 0;
    if (rank > bestRank) {
      best = g.role;
      bestRank = rank;
    }
  }
  return best;
}

export function canModerate(grants: { game_id: string; role: string }[], gameId: string): boolean {
  return (ROLE_RANK[effectiveRole(grants, gameId)] || 0) >= ROLE_RANK.moderator;
}

export function humanizeId(id: string): string {
  return id
    .replace(/[_-]+/g, " ")
    .replace(/\b\w/g, (c) => c.toUpperCase());
}

export function plural(n: number, one: string, many = `${one}s`): string {
  return `${fmtNum(n)} ${n === 1 ? one : many}`;
}

// humanizeKey turns declared field/stat keys such as "rooms.open" or
// "partly_active" into readable labels. Ids are left untouched elsewhere.
export function humanizeKey(key: string): string {
  const text = key.replace(/[._-]+/g, " ").trim();
  if (!text) return key;
  return text.replace(/\b\w/g, (c) => c.toUpperCase());
}

export function scoreDirectionLabel(direction: string): string {
  return direction === "lower" ? "Lower is better" : "Higher is better";
}

export function identityLabel(identity: string): string {
  return identity === "persistent" ? "Persistent identity" : "Seat identity";
}

// fmtPctValue formats an already-percentage number (0-100) with at most one
// decimal place.
export function fmtPctValue(p: number): string {
  if (!isFinite(p)) return "—";
  const rounded = Math.round(p * 10) / 10;
  return `${Number.isInteger(rounded) ? rounded : rounded.toFixed(1)}%`;
}
