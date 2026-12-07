import { api } from "./api";

// The admin site's Deploy config page (GET /api/admin/config/deploy): the RIVOLT_* settings each server process
// started with in the last week. Values live in Git (Helm values in rivolt-infra); this only shows them. A setting
// that isn't on the server's allowlist comes with no value at all. Kept out of api.ts so none of it ships in the
// driver bundle.

export type DeployVar = { name: string; value?: string | null };
export type DeployReport = {
  pod: string;
  site: string;
  role: string;
  version: string;
  admin_only: boolean;
  demo: boolean;
  started_at: string;
  vars: DeployVar[] | null;
};
export type DeployConfig = { reports: DeployReport[]; keep_days: number; max: number };

export const deployConfig = { get: () => api.get<DeployConfig>("/api/admin/config/deploy") };

// A deployment: the pods that report the same site, role, version, mode and settings, newest start first.
// current: it runs the newest version seen for its site and mode (the version of the most recently started pod
// there); the others are earlier releases still in the report window. title is unique on the page.
export type DeployGroup = {
  key: string;
  site: string;
  role: string;
  version: string;
  admin_only: boolean;
  demo: boolean;
  vars: DeployVar[];
  pods: { pod: string; started_at: string }[];
  latest: string;
  current: boolean;
  title: string;
};

const varKey = (v: DeployVar) => (v.value == null ? `${v.name}\u0000` : `${v.name}=${v.value}`);
const modeOf = (r: Pick<DeployReport, "role" | "admin_only" | "demo">) => (r.admin_only ? "admin" : r.demo ? `${r.role || "all"} (demo)` : r.role || "all");
const t = (iso: string) => {
  const n = Date.parse(iso);
  return Number.isFinite(n) ? n : 0;
};

// groupReports folds pods with identical settings into one group: current deployments first, then earlier releases,
// each newest first. differing lists the names whose value, or whose presence, is not the same in every current
// group: a setting an old release had is history, not drift.
export function groupReports(reports: DeployReport[]): { groups: DeployGroup[]; differing: Set<string> } {
  const byKey = new Map<string, DeployGroup>();
  const newest = new Map<string, { at: number; version: string }>(); // site + mode -> the most recently started pod
  for (const r of reports) {
    const vars = [...(r.vars ?? [])].sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    const slot = JSON.stringify([r.site, modeOf(r)]);
    const n = newest.get(slot);
    if (!n || t(r.started_at) > n.at) newest.set(slot, { at: t(r.started_at), version: r.version });
    const key = JSON.stringify([r.site, r.role, r.version, r.admin_only, r.demo, vars.map(varKey)]);
    let g = byKey.get(key);
    if (!g) {
      g = { key, site: r.site, role: r.role, version: r.version, admin_only: r.admin_only, demo: r.demo, vars, pods: [], latest: r.started_at, current: false, title: "" };
      byKey.set(key, g);
    }
    g.pods.push({ pod: r.pod, started_at: r.started_at });
    if (t(r.started_at) > t(g.latest)) g.latest = r.started_at;
  }
  const all = [...byKey.values()];
  for (const g of all) g.current = newest.get(JSON.stringify([g.site, modeOf(g)]))?.version === g.version;
  const groups = all.sort((a, b) => Number(b.current) - Number(a.current) || t(b.latest) - t(a.latest));
  // Titles: an earlier release says so; groups that would still share a title are numbered.
  const base = groups.map((g) => groupTitle(g) + (g.current ? "" : " · earlier release"));
  const total = new Map<string, number>();
  for (const b of base) total.set(b, (total.get(b) ?? 0) + 1);
  const seen = new Map<string, number>();
  groups.forEach((g, i) => {
    const n = total.get(base[i]) ?? 1;
    const k = (seen.get(base[i]) ?? 0) + 1;
    seen.set(base[i], k);
    g.title = n > 1 ? `${base[i]} · ${k} of ${n}` : base[i];
  });
  const current = groups.filter((g) => g.current);
  const differing = new Set<string>();
  if (current.length > 1) {
    const names = new Set(current.flatMap((g) => g.vars.map((v) => v.name)));
    for (const name of names) {
      const values = new Set(current.map((g) => {
        const v = g.vars.find((x) => x.name === name);
        return v ? varKey(v) : "\u0001absent";
      }));
      if (values.size > 1) differing.add(name);
    }
  }
  return { groups, differing };
}

// groupTitle names a deployment: its site (or "no site"), role, mode and version.
export function groupTitle(g: Pick<DeployGroup, "site" | "role" | "version" | "admin_only" | "demo">): string {
  return [g.site || "no site", modeOf(g), g.version || "unknown version"].join(" · ");
}
