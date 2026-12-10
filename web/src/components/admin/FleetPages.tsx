import { useMemo, useRef, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { activityText, fleet, VEHICLE_FILTERS, vehicleFilter, vehicleName, type ActivityItem, type AdminVehicleRow } from "../../lib/adminFleet";
import { displayName, useUsersByIds } from "../../lib/adminUsersQuery";
import { MARK, Section, StatusLine, type AdminTone } from "./kit";
import { Spinner } from "../ui";

// The admin site's fleet tabs in the /dr page's shape: every vehicle (Fleet › Vehicles) and what happened across all
// accounts in the last day (Fleet › Activity), each under a status line; what is failing now is on Problems. Owners
// are shown by name, looked up only for the rows on screen, and each links to that user's page.

const errText = (e: unknown) => String((e as Error | null)?.message ?? "");
const link = "text-[var(--adm-act)] underline-offset-2 hover:underline";

function Owner({ id, names }: { id: string; names: ReturnType<typeof useUsersByIds>["byId"] }) {
  const u = names.get(id);
  return (
    <Link to={`/admin/users/${id}`} className={`${link} min-w-0 [overflow-wrap:anywhere]`}>
      {u ? displayName(u) : `${id.slice(0, 8)}…`}
    </Link>
  );
}

// A failed next page, said by its button (the rows already loaded stay): in words, with the reason.
function LoadFailed({ what, e }: { what: string; e: unknown }) {
  return (
    <p role="alert" data-load-failed className="mt-3 text-sm adm-tone-bad">
      Couldn't load {what}: {errText(e)}
    </p>
  );
}

function Tag({ tone, children }: { tone: AdminTone; children: ReactNode }) {
  return <span className={`adm-chip adm-tone-${tone}`}>{children}</span>;
}

// A vehicle's mark: LOOK when it streams but sent nothing for 2 h, OK when it streams, OFF when no pod streams it.
function vehicleTone(v: AdminVehicleRow): { tone: AdminTone; mark: string } {
  if (v.quiet) return { tone: "warn", mark: MARK.warn };
  if (v.streaming) return { tone: "ok", mark: MARK.ok };
  return { tone: "unknown", mark: "OFF" };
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
  // A failed first page or reload keeps the last read in the cache (or another filter's rows): none of it is shown as
  // current. A failed next page keeps the rows already loaded, and says so by its button.
  const stale = q.isError && !q.isFetchNextPageError;
  const rows = useMemo(() => (stale ? [] : (q.data?.pages.flatMap((p) => p.vehicles) ?? [])), [q.data, stale]);
  const names = useUsersByIds(rows.map((v) => v.user_id)).byId;
  // The counts come with the first page, from the same read as the rows (the quiet count is the No data filter's).
  const now = stale ? undefined : q.data?.pages[0]?.now;
  const hours = now?.quiet_after_hours ?? 2;
  const setFilter = (id: string) => setParams(id === "all" ? {} : { f: id }, { replace: true });

  const line: { tone: AdminTone; text: string; detail?: string } = stale
    ? { tone: "unknown", text: "Couldn't read the vehicles", detail: errText(q.error) }
    : !now
      ? { tone: "unknown", text: q.isLoading || q.isFetching ? "Checking the vehicles…" : "No counts in this read" }
      : now.quiet > 0
        ? { tone: "warn", text: `${now.quiet} streamed ${now.quiet === 1 ? "vehicle has" : "vehicles have"} sent no data for ${hours} h` }
        : now.streaming === 0
          ? // Same call as Pods and Status: nothing streaming is worth a look, not a green line.
            { tone: "warn", text: "No vehicle is streaming" }
          : { tone: "ok", text: "Every streamed vehicle is sending data" };
  return (
    <div data-admin-vehicles className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine
        tone={line.tone}
        text={line.text}
        detail={now ? <span data-fleet-now className="tabular-nums">Now: {now.streaming} streaming · {now.driving} driving · {now.charging} charging</span> : line.detail}
      >
        {now && now.quiet > 0 && f !== "quiet" && (
          <button type="button" className="adm-btn" data-kind="main" onClick={() => setFilter("quiet")}>
            Show them
          </button>
        )}
      </StatusLine>
      <Section title="Vehicles" id="fleet-vehicles">
        <div className="mb-3 flex flex-wrap gap-2">
          {VEHICLE_FILTERS.map((c) => (
            <button key={c.id} type="button" aria-pressed={f === c.id} onClick={() => setFilter(c.id)} className="adm-chip adm-filter">
              {c.label}
            </button>
          ))}
        </div>
        {(q.isLoading || (q.isFetching && q.isPlaceholderData)) && (
          <div data-loading>
            <Spinner />
          </div>
        )}
        {q.data && !stale && rows.length === 0 && <p className="text-sm text-[var(--adm-label)]">No vehicles match.</p>}
        {rows.length > 0 && (
          <ul aria-label="Vehicles" className="adm-card adm-list">
            {rows.map((v) => {
              const t = vehicleTone(v);
              return (
                <li key={v.id} data-vehicle={v.rivian_id} data-tone={t.tone}>
                  <span className={`adm-m adm-tone-${t.tone}`}>{t.mark}</span>
                  <div className="min-w-0 flex-1">
                    <span className="text-[var(--adm-ink)] [overflow-wrap:anywhere]">{vehicleName(v)}</span>
                    <span className="block min-w-0 text-xs text-[var(--adm-label)] [overflow-wrap:anywhere]">
                      <Owner id={v.user_id} names={names} /> · added {agoFrom(v.created_at)}
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-xs">
                    <span className={v.quiet ? "adm-tone-warn" : ""} title={v.last_data_at ?? ""}>
                      {v.last_data_at ? `data ${agoFrom(v.last_data_at)}` : "no data yet"}
                    </span>
                    {v.streaming ? <Tag tone="ok">streaming{v.pod ? ` · ${v.pod}` : ""}</Tag> : <span className="text-[var(--adm-label)]">not streaming</span>}
                    {v.quiet && <Tag tone="warn">no data {hours}h+</Tag>}
                    {v.driving && <Tag tone="act">driving</Tag>}
                    {v.open_charge && <Tag tone="act">charging</Tag>}
                    {v.streaming && v.power_state === "sleep" && !v.driving && !v.open_charge && <span className="text-[var(--adm-label)]">asleep</span>}
                    {v.sleep_safe && <Tag tone="unknown">sleep-safe</Tag>}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
        {/* No next page off a read that isn't shown: its cursor would bring the last read's rows back as current. */}
        {q.hasNextPage && !stale && !q.isPlaceholderData && (
          <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className="adm-btn mt-3">
            {q.isFetchingNextPage ? "Loading…" : "Load more"}
          </button>
        )}
        {q.isFetchNextPageError && <LoadFailed what="more vehicles" e={q.error} />}
      </Section>
    </div>
  );
}

const kindTone: Record<string, AdminTone> = { signup: "ok", drive: "unknown", charge: "act", import: "unknown" };
const failed = (it: ActivityItem) => it.kind === "import" && !!it.detail?.failed;

export function ActivityPage() {
  const q = useInfiniteQuery({
    queryKey: ["admin", "fleet", "activity"],
    queryFn: ({ pageParam }) => fleet.activity(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_before ?? undefined,
    retry: 0,
  });
  // A failed first read or Refresh shows nothing from the last read; a failed Load older keeps what is loaded.
  const stale = q.isError && !q.isFetchNextPageError;
  const items = useMemo(() => (stale ? [] : (q.data?.pages.flatMap((p) => p.items) ?? [])), [q.data, stale]);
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
  const bad = items.filter(failed).length;
  const line: { tone: AdminTone; text: string } = stale
    ? { tone: "unknown", text: q.data ? "Couldn't refresh the activity" : "Couldn't load the activity" }
    : bad > 0
      ? { tone: "warn", text: `${bad} ${bad === 1 ? "import" : "imports"} failed in the last ${hours} h` }
      : { tone: "act", text: `What happened in the last ${hours} h` };
  return (
    <div data-admin-activity className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine
        tone={line.tone}
        text={line.text}
        detail={stale ? `${errText(q.error)}. Nothing from the last read is shown.` : `Signups, drives, charges and imports across every account, newest first.${bad > 0 ? " Failed imports are marked." : ""}`}
      >
        {bad > 0 && (
          <Link to="/admin/problems" className="adm-btn" data-kind="main">
            Open Problems
          </Link>
        )}
        <button type="button" aria-disabled={q.isFetching} onClick={refresh} className="adm-btn aria-disabled:opacity-50">
          {q.isFetching && !q.isFetchingNextPage ? "Refreshing…" : "Refresh"}
        </button>
      </StatusLine>
      <Section title="Activity" id="fleet-activity">
        {q.isLoading && <Spinner />}
        {q.data && !stale && items.length === 0 && <p className="text-sm text-[var(--adm-label)]">Nothing in the last {hours} h.</p>}
        {items.length > 0 && (
          <ol aria-label="Activity, newest first" className="adm-card adm-list">
            {items.map((it) => {
              const tone = failed(it) ? "bad" : (kindTone[it.kind] ?? "unknown");
              return (
                <li key={`${it.kind}/${it.key}`} data-kind={it.kind} data-tone={tone}>
                  <time dateTime={it.at} title={new Date(it.at).toLocaleString()} className="w-16 shrink-0 text-xs text-[var(--adm-label)]">
                    {agoFrom(it.at)}
                  </time>
                  <span className={`min-w-0 flex-1 [overflow-wrap:anywhere] ${tone === "bad" ? "adm-tone-bad" : "text-[var(--adm-ink)]"}`}>{activityText(it)}</span>
                  <span className="min-w-0 text-xs [overflow-wrap:anywhere]">
                    <Owner id={it.user_id} names={names} />
                  </span>
                </li>
              );
            })}
          </ol>
        )}
        {/* No older page off a read that isn't shown: its cursor would bring the last read's items back as current. */}
        {q.hasNextPage && !stale && (
          <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className="adm-btn mt-3">
            {q.isFetchingNextPage ? "Loading…" : "Load older"}
          </button>
        )}
        {q.isFetchNextPageError && <LoadFailed what="older activity" e={q.error} />}
      </Section>
    </div>
  );
}
