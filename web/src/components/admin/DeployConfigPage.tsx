import { useMemo, useRef } from "react";
import { useQuery } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { deployConfig, groupReports } from "../../lib/adminDeployConfig";
import { Card, ErrorBox, Spinner } from "../ui";

// /admin/config/deploy: the RIVOLT_* settings every server process started with in the last week, one card per
// deployment (pods with the same site, role, version and settings). Read only: the values live in Git. A setting
// the server doesn't clear for display arrives with no value and shows as "set".

export function DeployConfigPage() {
  const q = useQuery({ queryKey: ["admin", "config", "deploy"], queryFn: deployConfig.get, retry: 0 });
  const { groups, differing } = useMemo(() => groupReports(q.data?.reports ?? []), [q.data]);
  const reloading = useRef(false);
  // aria-disabled, not disabled, while it reloads: a disabled button drops keyboard focus. The ref stops a second reload.
  const refresh = () => {
    if (reloading.current || q.isFetching) return;
    reloading.current = true;
    void q.refetch().finally(() => {
      reloading.current = false;
    });
  };
  const days = q.data?.keep_days ?? 7;
  return (
    <div data-admin-deploy className="min-w-0 space-y-4 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <p className="min-w-0 max-w-prose text-xs text-neutral-400">
          What each server process started with in the last {days} days: the current deployments first, then earlier releases. The values live in Git (the Helm values in rivolt-infra);
          change them there. A setting not cleared for display shows only as set.
        </p>
        <button type="button" aria-disabled={q.isFetching} onClick={refresh} className="rounded-md border border-neutral-700 px-2 py-1 text-xs text-neutral-200 hover:border-neutral-500 aria-disabled:opacity-40">
          {q.isFetching && !q.isLoading ? "Refreshing…" : "Refresh"}
        </button>
      </div>
      {q.isLoading && <Spinner />}
      {q.isError && <ErrorBox title="Couldn't load the deploy config" detail={String((q.error as Error).message)} />}
      {q.data && groups.length === 0 && <p className="text-sm text-neutral-400">No server has reported in the last {days} days.</p>}
      {differing.size > 0 && (
        <p data-deploy-differs className="text-sm text-amber-200">
          {differing.size === 1 ? "1 setting differs" : `${differing.size} settings differ`} between the current deployments: {[...differing].sort().join(", ")}.
        </p>
      )}
      {groups.map((g) => (
        <Card key={g.key} title={g.title}>
          <div data-deploy-group data-current={g.current} className="min-w-0 space-y-3 text-sm [overflow-wrap:anywhere]">
            <p className="text-xs text-neutral-400">
              {g.pods.length === 1 ? "1 pod" : `${g.pods.length} pods`}, last started <time dateTime={g.latest} title={new Date(g.latest).toLocaleString()}>{agoFrom(g.latest)}</time>:{" "}
              {g.pods.map((p) => p.pod).join(", ")}
            </p>
            {!g.current && <p className="text-xs text-neutral-400">An earlier release: newer pods of this site and role run another version. Not counted in what differs.</p>}
            {g.vars.length === 0 ? (
              <p className="text-neutral-400">No RIVOLT_ settings.</p>
            ) : (
              <table aria-label={`Settings, ${g.title}`} className="w-full table-fixed text-left text-xs">
                <thead className="text-neutral-400">
                  <tr>
                    <th scope="col" className="w-1/2 py-1 pr-3 font-normal">Setting</th>
                    <th scope="col" className="py-1 font-normal">Value</th>
                  </tr>
                </thead>
                <tbody>
                  {g.vars.map((v) => {
                    const diff = g.current && differing.has(v.name);
                    return (
                      <tr key={v.name} data-var={v.name} className={`border-t border-neutral-800 ${diff ? "text-amber-200" : "text-neutral-200"}`}>
                        <th scope="row" className="py-1 pr-3 align-top font-mono font-normal [overflow-wrap:anywhere]">
                          {v.name}
                          {diff && <span className="ml-1 rounded-full border border-amber-700 px-1.5 text-[10px] font-sans">differs</span>}
                        </th>
                        <td className="py-1 align-top font-mono [overflow-wrap:anywhere]">
                          {v.value == null ? <span className="font-sans text-neutral-400">set (value not shown)</span> : v.value === "" ? <span className="font-sans text-neutral-400">empty</span> : v.value}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )}
          </div>
        </Card>
      ))}
      {q.data && q.data.reports.length >= q.data.max && <p className="text-xs text-neutral-400">Only the latest {q.data.max} pods are listed.</p>}
    </div>
  );
}
