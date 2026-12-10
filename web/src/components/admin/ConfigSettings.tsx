import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, type AdminConfigHistory, type AdminConfigItem } from "../../lib/api";
import {
  WAKE_SETS, audienceValue, isOn, limitNumber, parseIDs, purgeMode, purgeValue, reviewLines, sameValue, stateLabel, vehicleSetValue, wakeValue,
  type AudienceValue, type KillSwitchValue, type LimitValue, type PurgeValue, type SwitchValue, type VehicleSetValue, type WakeValue,
} from "../../lib/adminConfig";
import { displayName, useUsersByIds } from "../../lib/adminUsersQuery";
import { formatDateTime } from "../../lib/format";
import { ErrorBox, Spinner } from "../ui";
import { Section, StatusLine, type AdminTone } from "./kit";
import { TypedConfirmDialog } from "../TypedConfirmDialog";
import { UserPicker } from "./UserPicker";
import { adminApi } from "../../lib/adminApi";

// Settings › Runtime: every runtime setting in the registry (internal/adminconfig), grouped, with what it does, who
// it affects and its state as the running code reads it, under one status line (the /dr page's shape). Each opens an
// editor here; a change is reviewed as before and after, a high-risk one needs its name typed, and the save carries
// the version that was read, so a change made meanwhile is never overwritten. ?edit=<name> opens that setting's
// editor (the Status page's "Pause Rivian calls…" and Signups' "Change the cap" link there).
const KEY = ["admin", "config"];
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function ConfigSettings() {
  const q = useQuery({ queryKey: KEY, queryFn: () => adminApi.adminConfig() });
  // ?revert=<audit row>: Revert from the audit log opens that setting's editor at the value before that change.
  const [params, setParams] = useSearchParams();
  const revertID = Number(params.get("revert")) || 0;
  const rq = useQuery({ queryKey: ["admin", "config-history", revertID], queryFn: () => adminApi.adminConfigHistory(revertID), enabled: revertID > 0, retry: 0 });
  const endRevert = () => setParams((p) => { p.delete("revert"); return p; }, { replace: true });
  const items = useMemo(() => q.data?.items ?? [], [q.data]);
  // updated_by is a user id when the change came through the admin site; anything else (psql) shows as written.
  const names = useUsersByIds(items.map((i) => i.updated_by).filter((x): x is string => !!x && UUID.test(x)));
  const groups = useMemo(() => {
    const m = new Map<string, AdminConfigItem[]>();
    for (const it of items) m.set(it.group, [...(m.get(it.group) ?? []), it]);
    return [...m.entries()];
  }, [items]);
  const editName = params.get("edit");
  const endEdit = () => setParams((p) => { p.delete("edit"); return p; }, { replace: true });
  if (q.isLoading) return <Spinner />;
  if (q.isError) {
    return (
      <div data-admin-settings>
        <StatusLine tone="unknown" text="Couldn't load the settings" detail={String((q.error as Error).message)} />
      </div>
    );
  }
  const line = settingsLine(items);
  const open = (name: string) => setParams((p) => { p.set("edit", name); return p; }, { replace: true });
  return (
    <div data-admin-settings className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine
        tone={line.tone}
        text={line.text}
        detail={
          <>
            {line.detail && <span className="block">{line.detail}</span>}
            <span className="block text-[var(--adm-label)]">
              A change applies on every pod within {q.data?.refresh_seconds ?? 10} s and is recorded in the{" "}
              <Link to="/admin/audit" className="text-[var(--adm-act)] underline-offset-2 hover:underline">audit log</Link>. Deploy-time configuration stays in Git.
            </span>
          </>
        }
      >
        {line.fix && editName !== line.fix.name && (
          <button type="button" className="adm-btn" data-kind="main" onClick={() => open(line.fix!.name)}>
            {line.fix.label}
          </button>
        )}
      </StatusLine>
      {rq.isError && <ErrorBox title="Can't revert that change" detail={String((rq.error as Error).message)} />}
      {groups.map(([group, list]) => (
        <Section key={group} title={group} id={`settings-${group.toLowerCase().replace(/[^a-z0-9]+/g, "-")}`}>
          <ul className="adm-card divide-y divide-[var(--adm-line)] !py-1">
            {list.map((it) => (
              <SettingRow
                key={it.name}
                item={it}
                revert={rq.data?.name === it.name ? rq.data : undefined}
                onRevertDone={endRevert}
                startOpen={editName === it.name}
                onClosed={editName === it.name ? endEdit : undefined}
                byName={(id) => {
                  const u = names.byId.get(id);
                  return u ? displayName(u) : id;
                }}
              />
            ))}
          </ul>
        </Section>
      ))}
    </div>
  );
}

// The Runtime tab's status line: an unreadable stored value first (the code ignores it), then a paused kill switch
// (every Rivian call stops), else all clear. Each names the one setting to open.
export function settingsLine(items: AdminConfigItem[]): { tone: AdminTone; text: string; detail?: string; fix?: { name: string; label: string } } {
  const bad = items.filter((i) => i.malformed);
  if (bad.length > 0) {
    return {
      tone: "unknown",
      text: `${bad.length} ${bad.length === 1 ? "setting's stored value" : "settings' stored values"} can't be read`,
      detail: `${bad.map((i) => i.label).join(", ")}: the running code doesn't use ${bad.length === 1 ? "it" : "them"}. Saving a new value replaces ${bad.length === 1 ? "it" : "them"}.`,
      fix: { name: bad[0].name, label: `Fix ${bad[0].label}` },
    };
  }
  const kill = items.find((i) => i.shape === "kill_switch");
  if (kill && isOn(kill)) {
    return { tone: "bad", text: "Rivian calls are paused for every user", detail: stateLabel(kill) ?? undefined, fix: { name: kill.name, label: "Resume Rivian calls…" } };
  }
  return { tone: "ok", text: `All ${items.length} settings read cleanly` };
}

type RowProps = {
  item: AdminConfigItem;
  byName: (id: string) => string;
  revert?: AdminConfigHistory;
  onRevertDone?: () => void;
  startOpen?: boolean; // opened by ?edit=<name>
  onClosed?: () => void;
};
function SettingRow({ item, byName, revert, onRevertDone, startOpen, onClosed }: RowProps) {
  const [editing, setEditing] = useState(!!startOpen);
  const rowRef = useRef<HTMLLIElement>(null);
  // Opened from a link (?edit=): bring it into view. A later ?edit= for this row (the status line's button) opens it too.
  useEffect(() => {
    if (!startOpen) return;
    setEditing(true);
    rowRef.current?.scrollIntoView({ block: "start" });
  }, [startOpen]);
  const shown = editing || !!revert;
  // When the editor closes (Close, or a save), focus goes back to the row's "Change…" button.
  const changeRef = useRef<HTMLButtonElement>(null);
  const refocus = useRef(false);
  useEffect(() => {
    if (!shown && refocus.current) {
      refocus.current = false;
      changeRef.current?.focus();
    }
  }, [shown]);
  const label = stateLabel(item);
  return (
    <li ref={rowRef} data-setting={item.name} className="scroll-mt-24 py-3">
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-2">
        <div className="min-w-[220px] flex-1">
          <div className="flex flex-wrap items-center gap-2 text-[var(--adm-ink)]">
            {item.label}
            {label !== null && (
              <span
                data-setting-state
                className={`rounded-full border px-2 py-0.5 text-xs ${isOn(item) ? "border-[var(--adm-ok)] text-[var(--adm-ok)]" : "border-[var(--adm-line)] text-[var(--adm-text)]"}`}
              >
                {label}
              </span>
            )}
            {item.risk === "high" && <span className="rounded-full border border-[var(--adm-bad)] px-2 py-0.5 text-xs text-[var(--adm-bad)]">High risk</span>}
          </div>
          <div className="mt-0.5 text-xs text-[var(--adm-dim)]">{item.description}</div>
          <div className="mt-0.5 text-xs text-[var(--adm-label)]">
            Affects {item.affects}
            {item.updated_at && (
              <> · Changed {formatDateTime(item.updated_at)}{item.updated_by ? ` by ${byName(item.updated_by)}` : ""}</>
            )}
            {item.editable && !item.updated_at && <> · Never set (default)</>}
          </div>
          {item.malformed && (
            <p data-setting-malformed className="mt-1 text-xs text-[var(--adm-bad)]">The stored value can't be read, so the code treats this setting as off. Saving a new value replaces it.</p>
          )}
          {(item.warnings ?? []).map((w) => (
            <p key={w} data-setting-warning className="mt-1 text-xs text-[var(--adm-warn)]">Stored value: {w}. The code reads it as shown; saving it here cleans it up.</p>
          ))}
        </div>
        {item.editable ? (
          !shown && (
            <button ref={changeRef} type="button" onClick={() => setEditing(true)} aria-label={`Change ${item.label}`} className="adm-btn">
              Change…
            </button>
          )
        ) : (
          item.edited_at && (
            <Link to={item.edited_at} className="text-xs text-[var(--adm-ok)] underline underline-offset-2">
              Edited on its own page
            </Link>
          )
        )}
      </div>
      {shown && (
        <SettingEditor
          key={revert?.audit_id ?? "edit"}
          item={item}
          revert={revert}
          onDone={() => {
            refocus.current = true;
            setEditing(false);
            if (revert) onRevertDone?.();
            onClosed?.();
          }}
        />
      )}
    </li>
  );
}

type Choice = "nobody" | "selected" | "everyone";
const choiceOf = (v: { all?: boolean; users?: string[] } | undefined): Choice => (v?.all ? "everyone" : (v?.users?.length ?? 0) > 0 ? "selected" : "nobody");
const lines = (ids: string[] | undefined) => (ids ?? []).join("\n");

function SettingEditor({ item: live, revert, onDone }: { item: AdminConfigItem; revert?: AdminConfigHistory; onDone: () => void }) {
  const qc = useQueryClient();
  // The setting as it was when the editor opened. The list can reload meanwhile (another row saved, a
  // refetch); the edit, its review and the version it saves with all stay the ones that were loaded, so
  // a change someone made since is a 409, never silently overwritten.
  const [item] = useState(live);
  // The editor starts from the value as the code reads it, so what is shown is what is changed.
  // A revert starts from the value before the reverted change; the review still compares with what is stored now.
  const start = (revert ? revert.before_effective ?? {} : item.malformed ? {} : item.effective ?? {}) as Record<string, unknown>;
  const [aud, setAud] = useState<Choice>(choiceOf(start as AudienceValue));
  const [users, setUsers] = useState<string[]>((start as AudienceValue).users ?? []);
  // The purge deletes accounts: turned on from off, it starts as a dry run; acting is a separate choice.
  const [dryRun, setDryRun] = useState(!!(start as PurgeValue).dry_run || purgeMode(start as PurgeValue) === "off");
  const [vs, setVs] = useState<{ all: boolean; vehicles: string; except: string }>({
    all: !!(start as VehicleSetValue).all, vehicles: lines((start as VehicleSetValue).vehicles), except: lines((start as VehicleSetValue).except),
  });
  const w0 = start as WakeValue;
  const [wake, setWake] = useState(() =>
    Object.fromEntries(WAKE_SETS.map((s) => [s.key, { all: !!w0[s.key]?.all, vehicles: lines(w0[s.key]?.vehicles), except: lines(w0[s.key]?.except) }])) as Record<
      (typeof WAKE_SETS)[number]["key"],
      { all: boolean; vehicles: string; except: string }
    >,
  );
  const ks = start as KillSwitchValue;
  const [paused, setPaused] = useState(!!ks.paused);
  const [reason, setReason] = useState(ks.reason ?? "");
  const [enabled, setEnabled] = useState(!!(start as SwitchValue).enabled);
  const field = item.limit_field ?? "limit";
  const [limit, setLimit] = useState(String((start as LimitValue)[field] ?? 0));
  // Durations start empty (the default) unless the stored value sets them; then they start at what the
  // code applies (clamped). An untouched default is never written into the stored value.
  // Go reads JSON keys case-insensitively, so "Hold_Max" counts as set.
  const storedKeys = Object.keys(((revert ? revert.before : item.value) ?? {}) as object).map((k) => k.toLowerCase());
  const [checkEvery, setCheckEvery] = useState(storedKeys.includes("hold_check_every") ? w0.hold_check_every ?? "" : "");
  const [holdMax, setHoldMax] = useState(storedKeys.includes("hold_max") ? w0.hold_max ?? "" : "");
  // The draft that was put up for review: any edit after that takes the review down again.
  const [reviewed, setReviewed] = useState<string | null>(null);
  const [stale, setStale] = useState<AdminConfigItem | null>(null);

  const draft: unknown = (() => {
    switch (item.shape) {
      case "kill_switch":
        return reason.trim() ? { paused, reason: reason.trim() } : { paused };
      case "switch":
        return { enabled };
      case "limit":
        return { [field]: limitNumber(limit) ?? limit };
      case "audience":
        return audienceValue(aud, users);
      case "inactive_purge":
        return purgeValue(dryRun, aud, users);
      case "vehicle_set":
        return vehicleSetValue({ all: vs.all, vehicles: parseIDs(vs.vehicles), except: parseIDs(vs.except) });
      case "wake_safety":
        return wakeValue({
          ...Object.fromEntries(WAKE_SETS.map((s) => [s.key, { all: wake[s.key].all, vehicles: parseIDs(wake[s.key].vehicles), except: parseIDs(wake[s.key].except) }])),
          hold_check_every: checkEvery,
          hold_max: holdMax,
        });
    }
    return {};
  })();
  const before = item.malformed ? {} : item.effective;
  const [initial] = useState(() => JSON.stringify(draft));
  // Nothing to save when the draft is what was loaded, unless the stored value needs cleaning up.
  const unchanged = !item.malformed && (revert ? !reviewLines(item.shape, before, draft, undefined, item.limit_field).some((l) => l.changed) : !(item.warnings?.length) && sameValue(draft, JSON.parse(initial)));
  const needsUsers = (item.shape === "audience" || item.shape === "inactive_purge") && aud === "selected" && users.length === 0;

  const save = useMutation({
    mutationFn: (confirm?: string) =>
      // if_updated_at goes back exactly as the server sent it: a string, never a Date.
      adminApi.adminConfigFlagPut(item.name, {
        value: draft,
        if_updated_at: item.updated_at ?? "",
        ...(confirm ? { confirm } : {}),
        ...(revert ? { revert_of: revert.audit_id } : {}),
      }),
    onSuccess: (res) => {
      qc.setQueryData(KEY, (prev: { items: AdminConfigItem[] } | undefined) =>
        prev && res.item ? { ...prev, items: prev.items.map((x) => (x.name === item.name ? res.item! : x)) } : prev,
      );
      void qc.invalidateQueries({ queryKey: KEY });
      void qc.invalidateQueries({ queryKey: ["admin", "audit"] });
      onDone();
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 409) {
        const cur = (err.body as { current?: AdminConfigItem } | null)?.current ?? null;
        setStale(cur);
        setReviewed(null);
        void qc.invalidateQueries({ queryKey: KEY });
      }
    },
  });

  const userIDs = [...((before as AudienceValue | undefined)?.users ?? []), ...((draft as AudienceValue).users ?? [])];
  const names = useUsersByIds(item.shape === "audience" || item.shape === "inactive_purge" ? userIDs : []);
  const nameOf = (id: string) => {
    const u = names.byId.get(id);
    return u ? displayName(u) : id;
  };
  const reviewing = reviewed !== null && reviewed === JSON.stringify(draft);
  const setReviewing = (on: boolean) => setReviewed(on ? JSON.stringify(draft) : null);
  const review = reviewLines(item.shape, before, draft, nameOf, item.limit_field);
  const badLimit = item.shape === "limit" && limitNumber(limit) === null;
  const reviewTable = (
    <table data-setting-review className="mt-2 w-full text-left text-xs">
      <thead>
        <tr className="text-[var(--adm-dim)]"><th className="py-1 pr-3 font-medium">Now</th><th className="py-1 font-medium">After</th></tr>
      </thead>
      <tbody>
        {review.map((r) => (
          <tr key={`${r.before}|${r.after}`} data-changed={r.changed || undefined} className={r.changed ? "text-[var(--adm-ink)]" : "text-[var(--adm-label)]"}>
            <td className="py-0.5 pr-3">{r.before}</td>
            <td className="py-0.5">
              {r.changed ? <strong>{r.after}</strong> : r.after}
              {r.changed && <span className="ml-1.5 rounded border border-[var(--adm-warn)] px-1 text-[10px] uppercase tracking-wide text-[var(--adm-warn)]">changes</span>}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );

  const vehicleFields = (
    prefix: string,
    v: { all: boolean; vehicles: string; except: string },
    set: (next: { all: boolean; vehicles: string; except: string }) => void,
  ) => (
    <fieldset className="space-y-2">
      <legend className="text-xs font-medium text-[var(--adm-dim)]">{prefix}</legend>
      <label className="flex items-center gap-1.5 text-sm text-[var(--adm-ink)]">
        <input type="checkbox" checked={v.all} onChange={(e) => set({ ...v, all: e.target.checked })} /> Every vehicle
      </label>
      {!v.all && (
        <label className="block text-xs text-[var(--adm-dim)]">
          Vehicle ids, one per line
          <textarea aria-label={`${prefix}: vehicle ids`} value={v.vehicles} onChange={(e) => set({ ...v, vehicles: e.target.value })} rows={2} className="input mt-1 !w-full font-mono sm:!w-80" />
        </label>
      )}
      <label className="block text-xs text-[var(--adm-dim)]">
        Except, one per line
        <textarea aria-label={`${prefix}: except`} value={v.except} onChange={(e) => set({ ...v, except: e.target.value })} rows={1} className="input mt-1 !w-full font-mono sm:!w-80" />
      </label>
    </fieldset>
  );

  // Focus follows the step: into the editor when it opens, onto the review when it is shown.
  const editorRef = useRef<HTMLDivElement>(null);
  const reviewRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    editorRef.current?.focus();
  }, []);
  // Leaving the review (Back, Cancel) returns focus to "Review change…".
  const reviewBtnRef = useRef<HTMLButtonElement>(null);
  const wasReviewing = useRef(false);
  useEffect(() => {
    if (reviewing) reviewRef.current?.focus();
    else if (wasReviewing.current) reviewBtnRef.current?.focus();
    wasReviewing.current = reviewing;
  }, [reviewing]);

  return (
    <div
      ref={editorRef}
      tabIndex={-1}
      role="group"
      aria-label={`Change ${item.label}`}
      data-setting-editor
      className="mt-3 space-y-3 rounded-md border border-[var(--adm-line)] p-3 outline-none focus-visible:ring-1 focus-visible:ring-[var(--adm-act)]"
    >
      {revert && (
        <p data-setting-revert className="text-xs text-[var(--adm-text)]">
          Reverting the change of {formatDateTime(revert.at)}: this starts from the value before it
          {revert.before_missing ? " (never set, the default)" : ""}. {unchanged ? "The setting already has that value." : "Review it against the value stored now."}
          {revert.changed_since && <strong className="block text-[var(--adm-warn)]">The setting was changed again after that change; reverting it also undoes those later changes.</strong>}
        </p>
      )}
      {stale && (
        <p role="alert" data-setting-stale className="text-xs text-[var(--adm-warn)]">
          Someone changed this setting after you opened it. It now reads: {stale.malformed ? "off (unreadable value)" : stateLabel(stale) ?? "changed"}. Close and reopen it to edit the current value.
        </p>
      )}
      {item.shape === "kill_switch" && (
        <div className="space-y-2">
          <label className="flex items-center gap-1.5 text-sm text-[var(--adm-ink)]">
            <input type="checkbox" checked={paused} onChange={(e) => setPaused(e.target.checked)} /> Pause every Rivian call for every user
          </label>
          <label className="block text-xs text-[var(--adm-dim)]">
            Reason (shown here and kept with the setting)
            <input type="text" value={reason} maxLength={200} onChange={(e) => setReason(e.target.value)} className="input mt-1 !w-full sm:!w-96" />
          </label>
        </div>
      )}
      {item.shape === "switch" && (
        <label className="flex items-center gap-1.5 text-sm text-[var(--adm-ink)]">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> On
        </label>
      )}
      {item.shape === "limit" && (
        <label className="block text-xs text-[var(--adm-dim)]">
          {field === "daily_limit" ? "Calls per user per day (0: no cap)" : "Accounts allowed (0 blocks every new signup)"}
          <input type="text" inputMode="numeric" value={limit} onChange={(e) => setLimit(e.target.value)} aria-invalid={badLimit || undefined} className="input mt-1 !w-32 font-mono" />
          {badLimit && <span role="alert" className="mt-1 block text-[var(--adm-bad)]">A whole number from {item.limit_min ?? 0} to 1,000,000.</span>}
        </label>
      )}
      {item.shape === "inactive_purge" && (
        <label className="flex items-center gap-1.5 text-sm text-[var(--adm-ink)]">
          <input type="checkbox" checked={dryRun} onChange={(e) => setDryRun(e.target.checked)} /> Dry run: count candidates in the log, send and delete nothing
        </label>
      )}
      {(item.shape === "audience" || item.shape === "inactive_purge") && (
        <>
          <fieldset>
            <legend className="text-xs font-medium text-[var(--adm-dim)]">{item.shape === "inactive_purge" ? "Accounts it may act on" : "On for"}</legend>
            <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-sm text-[var(--adm-ink)]">
              {([["nobody", "Nobody"], ["selected", "Selected users"], ["everyone", item.shape === "inactive_purge" ? "Every eligible account" : "Everyone"]] as const).map(([id, l]) => (
                <label key={id} className="flex items-center gap-1.5">
                  <input type="radio" name={`${item.name}-audience`} checked={aud === id} onChange={() => setAud(id)} />
                  {l}
                </label>
              ))}
            </div>
          </fieldset>
          {aud === "selected" && <UserPicker label={item.label} picked={users} onChange={setUsers} />}
        </>
      )}
      {item.shape === "vehicle_set" && vehicleFields("Vehicles", vs, setVs)}
      {item.shape === "wake_safety" && (
        <>
          {WAKE_SETS.map((s) => (
            <div key={s.key}>{vehicleFields(s.label, wake[s.key], (next) => setWake((p) => ({ ...p, [s.key]: next })))}</div>
          ))}
          <div className="flex flex-wrap gap-4">
            <label className="block text-xs text-[var(--adm-dim)]">
              Wake check while held (1m to 15m)
              <input value={checkEvery} onChange={(e) => setCheckEvery(e.target.value)} placeholder="5m" className="input mt-1 !w-28" />
            </label>
            <label className="block text-xs text-[var(--adm-dim)]">
              Longest hold (5m to 2h)
              <input value={holdMax} onChange={(e) => setHoldMax(e.target.value)} placeholder="30m" className="input mt-1 !w-28" />
            </label>
          </div>
        </>
      )}

      {reviewing ? (
        <div ref={reviewRef} tabIndex={-1} data-setting-review-step className="outline-none">
        {item.risk === "high" ? (
          <TypedConfirmDialog
            title={`Change ${item.label}?`}
            detail="This setting can delete data or stop service. Check the change, then type the setting's name."
            phrase={item.name}
            confirmLabel={save.isPending ? "Saving…" : "Save change"}
            busy={save.isPending}
            onConfirm={() => save.mutate(item.name)}
            onCancel={() => setReviewing(false)}
          >
            {reviewTable}
          </TypedConfirmDialog>
        ) : (
          <div role="alertdialog" aria-label={`Change ${item.label}?`} className="rounded-md border border-[var(--adm-line)] bg-[var(--adm-bg)] p-3 text-sm">
            <p className="font-medium text-[var(--adm-ink)]">Change {item.label}?</p>
            {reviewTable}
            <div className="mt-2 flex gap-2">
              <button type="button" disabled={save.isPending} onClick={() => save.mutate(undefined)} className="adm-btn" data-kind="main">
                {save.isPending ? "Saving…" : "Save change"}
              </button>
              <button type="button" onClick={() => setReviewing(false)} className="adm-btn">Back</button>
            </div>
          </div>
        )}
        </div>
      ) : (
        <div className="flex gap-2">
          <button
            ref={reviewBtnRef}
            type="button"
            disabled={unchanged || needsUsers || badLimit || !!stale}
            onClick={() => setReviewing(true)}
            className="adm-btn" data-kind="main"
          >
            Review change…
          </button>
          <button type="button" onClick={onDone} className="adm-btn">Close</button>
        </div>
      )}
      {save.isError && !(save.error instanceof ApiError && save.error.status === 409) && (
        <p role="alert" className="text-xs text-[var(--adm-bad)]">Not saved: {String((save.error as Error).message)}</p>
      )}
    </div>
  );
}
