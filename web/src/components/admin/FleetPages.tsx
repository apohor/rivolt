import { useMemo, useRef } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { activityText, errorKindInfo, fleet, VEHICLE_FILTERS, vehicleFilter, vehicleName, type ActivityItem } from "../../lib/adminFleet";
import { displayName, useUsersByIds } from "../../lib/adminUsersQuery";
import { Card, ErrorBox, Spinner } from "../ui";

// The admin site's fleet pages: every vehicle (/admin/vehicles), what happened across all accounts in the last
// day (/admin/activity) and what is failing now (/admin/errors). Owners are shown by name, looked up only for the
// rows on screen, and each links to that user's page.

const errText = (e: unknown) => String((e as Error).message);
const link = "text-emerald-300 underline-offset-2 hover:underline";
const moreBtn = "mt-3 rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500 disabled:opacity-40";

function Owner({ id, names }: { id: string; names: ReturnType<typeof useUsersByIds>["byId"] }) {
  const u = names.get(id);
  return (
    <Link to={`/admin/users/${id}`} className={`${link} min-w-0 [overflow-wrap:anywhere]`}>
      {u ? displayName(u) : `${id.slice(0, 8)}…`}
    </Link>
  );
}

function Badge({ tone, children }: { tone: "ok" | "bad" | "info"; children: React.ReactNode }) {
  const c = tone === "ok" ? "border-emerald-800 text-emerald-300" : tone === "bad" ? "border-rose-700 bg-rose-950/50 text-rose-200" : "border-sky-800 text-sky-300";
  return <span className={`rounded-full border px-2 py-0.5 text-[11px] ${c}`}>{children}</span>;
}

export function VehiclesPage() {
  const [params, setParams] = useSearchParams();
  const f = vehicleFilter(params.get("f"));
  const q = useInfiniteQuery({
    queryKey: ["admin", "fleet", "vehicles", f],
    queryFn: ({ pageParam }) => fleet.vehicles(f, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next || undefined,
    placeholderData: keepPreviousData,
    retry: 0,
  });
  const rows = useMemo(() => q.data?.pages.flatMap((p) => p.vehicles) ?? [], [q.data]);
  const names = useUsersByIds(rows.map((v) => v.user_id)).byId;
  const now = q.data?.pages[0]?.now;
  return (
    <Card title="Vehicles">
      <div data-admin-vehicles className="min-w-0 space-y-3 text-sm [overflow-wrap:anywhere]">
        {now && (
          <p data-fleet-now className="tabular-nums text-neutral-300">
            Now: {now.streaming} streaming · {now.driving} driving · {now.charging} charging
          </p>
        )}
        <div className="flex flex-wrap gap-2">
          {VEHICLE_FILTERS.map((c) => (
            <button
              key={c.id}
              type="button"
              aria-pressed={f === c.id}
              onClick={() => setParams(c.id === "all" ? {} : { f: c.id }, { replace: true })}
              className={`rounded-full border px-2.5 py-1 text-xs ${f === c.id ? "border-emerald-600 bg-emerald-950/50 text-emerald-200" : "border-neutral-700 text-neutral-300 hover:border-neutral-500"}`}
            >
              {c.label}
            </button>
          ))}
        </div>
        {(q.isLoading || (q.isFetching && q.isPlaceholderData)) && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the vehicles" detail={errText(q.error)} />}
        {q.data && rows.length === 0 && <p className="text-neutral-400">No vehicles match.</p>}
        <ul aria-label="Vehicles" className="divide-y divide-neutral-800">
          {rows.map((v) => (
            <li key={v.id} data-vehicle={v.rivian_id} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 py-2">
              <div className="min-w-0">
                <span className="text-neutral-100 [overflow-wrap:anywhere]">{vehicleName(v)}</span>
                <span className="block min-w-0 text-xs text-neutral-400 [overflow-wrap:anywhere]">
                  <Owner id={v.user_id} names={names} /> · added {agoFrom(v.created_at)}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-2 text-xs">
                <span className={v.quiet ? "text-rose-300" : "text-neutral-300"} title={v.last_data_at ?? ""}>
                  {v.last_data_at ? `data ${agoFrom(v.last_data_at)}` : "no data yet"}
                </span>
                {v.streaming ? <Badge tone="ok">streaming{v.pod ? ` · ${v.pod}` : ""}</Badge> : <span className="text-neutral-500">not streaming</span>}
                {v.quiet && <Badge tone="bad">no data 2h+</Badge>}
                {v.driving && <Badge tone="info">driving</Badge>}
                {v.open_charge && <Badge tone="info">charging</Badge>}
                {v.streaming && v.power_state === "sleep" && !v.driving && !v.open_charge && <span className="text-neutral-400">asleep</span>}
                {v.sleep_safe && <Badge tone="info">sleep-safe</Badge>}
              </div>
            </li>
          ))}
        </ul>
        {q.hasNextPage && (
          <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className={moreBtn}>
            {q.isFetchingNextPage ? "Loading…" : "Load more"}
          </button>
        )}
      </div>
    </Card>
  );
}

const kindTone: Record<string, string> = { signup: "border-emerald-800", drive: "border-neutral-700", charge: "border-sky-800", import: "border-neutral-700" };
const bad = (it: ActivityItem) => it.kind === "import" && !!it.detail?.failed;

export function ActivityPage() {
  const q = useInfiniteQuery({
    queryKey: ["admin", "fleet", "activity"],
    queryFn: ({ pageParam }) => fleet.activity(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_before ?? undefined,
    retry: 0,
  });
  const items = useMemo(() => q.data?.pages.flatMap((p) => p.items) ?? [], [q.data]);
  const names = useUsersByIds(items.map((i) => i.user_id)).byId;
  // One reload at a time: a double click must not start a second before the button re-renders disabled.
  const reloading = useRef(false);
  // aria-disabled, not disabled, while it reloads: a disabled button drops keyboard focus. The ref stops a second reload.
  const refresh = () => {
    if (reloading.current || q.isFetching) return;
    reloading.current = true;
    void q.refetch().finally(() => {
      reloading.current = false;
    });
  };
  const hours = q.data?.pages[0]?.window_hours ?? 24;
  return (
    <Card
      title="Live activity"
      actions={
        <button type="button" aria-disabled={q.isFetching} onClick={refresh} className="rounded-md border border-neutral-700 px-2 py-1 text-xs text-neutral-200 hover:border-neutral-500 aria-disabled:opacity-40">
          {q.isFetching && !q.isFetchingNextPage ? "Refreshing…" : "Refresh"}
        </button>
      }
    >
      <div data-admin-activity className="min-w-0 text-sm [overflow-wrap:anywhere]">
        <p className="mb-2 text-xs text-neutral-400">Signups, drives, charges and imports across every account in the last {hours} h, newest first.</p>
        {q.isLoading && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the activity" detail={errText(q.error)} />}
        {q.data && items.length === 0 && <p className="text-neutral-400">Nothing in the last {hours} h.</p>}
        <ol aria-label="Activity, newest first" className="space-y-1">
          {items.map((it) => (
            <li key={`${it.kind}/${it.key}`} data-kind={it.kind} className={`flex flex-wrap items-baseline gap-x-3 border-l-2 pl-3 ${bad(it) ? "border-rose-700 text-rose-200" : `${kindTone[it.kind] ?? "border-neutral-700"} text-neutral-200`}`}>
              <time dateTime={it.at} title={new Date(it.at).toLocaleString()} className="w-16 shrink-0 text-xs text-neutral-400">
                {agoFrom(it.at)}
              </time>
              <span className="min-w-0 [overflow-wrap:anywhere]">{activityText(it)}</span>
              <span className="min-w-0 text-xs [overflow-wrap:anywhere]">
                <Owner id={it.user_id} names={names} />
              </span>
            </li>
          ))}
        </ol>
        {q.hasNextPage && (
          <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className={moreBtn}>
            {q.isFetchingNextPage ? "Loading…" : "Load older"}
          </button>
        )}
      </div>
    </Card>
  );
}

export function ErrorsPage() {
  const q = useQuery({ queryKey: ["admin", "fleet", "errors"], queryFn: fleet.errors, retry: 0 });
  const names = useUsersByIds(q.data?.kinds.flatMap((k) => k.user_ids) ?? []).byId;
  return (
    <div data-admin-errors className="min-w-0 space-y-4 [overflow-wrap:anywhere]">
      {q.isLoading && <Spinner />}
      {q.isError && <ErrorBox title="Couldn't load the errors" detail={errText(q.error)} />}
      {q.data && (
        <p className="text-xs text-neutral-400">
          What is failing across the fleet now. Firing alerts are on <Link to="/admin" className={link}>Home</Link>.
        </p>
      )}
      <div className="grid gap-4 lg:grid-cols-2 [&>*]:min-w-0">
        {q.data?.kinds.map((k) => {
          const info = errorKindInfo(k.kind, q.data);
          return (
            <Card key={k.kind} title={`${info.title} (${k.count})`}>
              <div data-error-kind={k.kind} className="space-y-2 text-sm">
                <p className="text-xs text-neutral-400">{info.about}</p>
                {k.count === 0 ? (
                  <p className="text-emerald-300">None.</p>
                ) : (
                  <>
                    {k.reasons && k.reasons.length > 0 && (
                      <ul aria-label="Reasons" className="space-y-0.5 text-xs text-neutral-300 [overflow-wrap:anywhere]">
                        {k.reasons.map((r) => (
                          <li key={r.reason}>
                            <span className="tabular-nums text-neutral-400">{r.count}×</span> {r.reason || "no reason recorded"}
                          </li>
                        ))}
                      </ul>
                    )}
                    <ul aria-label="Accounts" className="flex flex-wrap gap-x-3 gap-y-1 [overflow-wrap:anywhere]">
                      {k.user_ids.map((id) => (
                        <li key={id}>
                          <Owner id={id} names={names} />
                        </li>
                      ))}
                    </ul>
                    {k.count > k.user_ids.length && (
                      <p className="text-xs text-neutral-400">
                        {k.user_ids.length} of {k.count} shown.
                        {info.listPath && (
                          <>
                            {" "}
                            <Link to={info.listPath} className={link}>
                              See all in Users
                            </Link>
                          </>
                        )}
                      </p>
                    )}
                  </>
                )}
              </div>
            </Card>
          );
        })}
      </div>
    </div>
  );
}
