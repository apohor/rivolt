import { api } from "./api";

// The admin site's Deploy config page (GET /api/admin/config/deploy): the RIVOLT_* settings each server process
// started with in the last week. Values live in Git (Helm values in rivolt-infra); this only shows them. A setting
// that isn't on the server's allowlist comes with no value at all. Kept out of api.ts so none of it ships in the
// driver bundle.

export type DeployVar = { name: string; value?: string };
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
};

const varKey = (v: DeployVar) => (v.value === undefined ? `${v.name}\u0000` : `${v.name}=${v.value}`);

// groupReports folds pods with identical settings into one group, ordered by their newest start (reports already
// come newest first). differing lists the names whose value, or whose presence, is not the same in every group.
export function groupReports(reports: DeployReport[]): { groups: DeployGroup[]; differing: Set<string> } {
  const byKey = new Map<string, DeployGroup>();
  for (const r of reports) {
    const vars = [...(r.vars ?? [])].sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    const key = JSON.stringify([r.site, r.role, r.version, r.admin_only, r.demo, vars.map(varKey)]);
    let g = byKey.get(key);
    if (!g) {
      g = { key, site: r.site, role: r.role, version: r.version, admin_only: r.admin_only, demo: r.demo, vars, pods: [], latest: r.started_at };
      byKey.set(key, g);
    }
    g.pods.push({ pod: r.pod, started_at: r.started_at });
    if (Date.parse(r.started_at) > Date.parse(g.latest)) g.latest = r.started_at;
  }
  const groups = [...byKey.values()].sort((a, b) => Date.parse(b.latest) - Date.parse(a.latest));
  const differing = new Set<string>();
  if (groups.length > 1) {
    const names = new Set(groups.flatMap((g) => g.vars.map((v) => v.name)));
    for (const n of names) {
      const seen = new Set(groups.map((g) => {
        const v = g.vars.find((x) => x.name === n);
        return v ? varKey(v) : "\u0001absent";
      }));
      if (seen.size > 1) differing.add(n);
    }
  }
  return { groups, differing };
}

// groupTitle names a deployment: its site (or "no site"), role, mode and version.
export function groupTitle(g: Pick<DeployGroup, "site" | "role" | "version" | "admin_only" | "demo">): string {
  const mode = g.admin_only ? "admin" : g.demo ? `${g.role || "all"} (demo)` : g.role || "all";
  return [g.site || "no site", mode, g.version || "unknown version"].join(" · ");
}
