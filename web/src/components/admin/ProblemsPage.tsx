import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { adminApi } from "../../lib/adminApi";
import { errorKindInfo, fleet, type FleetErrorKind, type FleetErrors } from "../../lib/adminFleet";
import { agoFrom } from "../../lib/adminFormat";
import { displayName, useUsersByIds } from "../../lib/adminUsersQuery";
import { grafanaBaseURL } from "../../lib/config";
import type { IdpDeleteFailure } from "../../lib/api";
import { HealthRows, Section, StatusLine, type AdminTone, type HealthRow } from "./kit";
import { Spinner } from "../ui";

const EVERY = 30_000;
const link = "text-[var(--adm-act)] underline-offset-2 hover:underline";
const errText = (e: unknown) => String((e as Error | null)?.message ?? "");

// Problems: everything open that needs someone, in one list. Firing alerts, what is failing across the fleet (by kind,
// with the accounts), sign-in removals that failed after an account was deleted, and settings whose stored value
// doesn't decode. Each row carries its own action; kinds with nothing open are listed below as clear.
export function ProblemsPage() {
  const qc = useQueryClient();
  const health = useQuery({ queryKey: ["admin", "health-summary"], queryFn: () => adminApi.adminHealthSummary(), refetchInterval: EVERY, retry: 0 });
  const errors = useQuery({ queryKey: ["admin", "fleet", "errors"], queryFn: fleet.errors, refetchInterval: EVERY, retry: 0 });
  const idp = useQuery({ queryKey: ["admin", "idp-failures"], queryFn: () => adminApi.adminIdpFailures(), refetchInterval: EVERY, retry: 0 });
  const config = useQuery({ queryKey: ["admin", "config"], queryFn: () => adminApi.adminConfig(), refetchInterval: EVERY, retry: 0 });
  const retry = useMutation({
    mutationFn: (id: string) => adminApi.adminRetryIdpFailure(id),
    onSettled: () => qc.invalidateQueries({ queryKey: ["admin", "idp-failures"] }),
  });
  const names = useUsersByIds(errors.data?.kinds.flatMap((k) => k.user_ids) ?? []).byId;
  const grafana = grafanaBaseURL();

  if (health.isLoading || errors.isLoading || idp.isLoading || config.isLoading) return <Spinner />;

  const open: HealthRow[] = [];
  const unread: string[] = [];

  // Firing alerts: from the health summary's Alertmanager read.
  if (health.isError || !health.data || health.data.alerts.status !== "ok") unread.push("alerts");
  else {
    for (const a of health.data.alerts.items) {
      const critical = a.severity === "critical" || a.severity === "page";
      open.push({
        id: `alert-${a.name}-${a.since}`,
        tone: critical ? "bad" : "warn",
        label: "Alert",
        text: `${a.name} · ${a.severity} · firing since ${agoFrom(a.since)}`,
        action: grafana ? <a href={grafana} target="_blank" rel="noopener noreferrer" className={link}>Grafana ↗</a> : undefined,
      });
    }
  }

  // The fleet's failing kinds.
  const clear: FleetErrorKind[] = [];
  if (errors.isError || !errors.data) unread.push("fleet errors");
  else {
    for (const k of errors.data.kinds) {
      if (k.count <= 0) {
        clear.push(k);
        continue;
      }
      const info = errorKindInfo(k.kind, errors.data);
      open.push({
        id: `kind-${k.kind}`,
        tone: "warn",
        label: `${info.title} (${k.count})`,
        text: <KindDetail k={k} e={errors.data} names={names} />,
        action: info.listPath ? <Link to={info.listPath} className={link}>See all in Users</Link> : undefined,
      });
    }
  }

  // Sign-in removals that failed after the account was deleted.
  if (idp.isError) unread.push("sign-in removal failures");
  // A failed refetch keeps the last list in the cache: show none of it rather than rows that may be gone.
  for (const f of idp.isError ? [] : (idp.data ?? [])) {
    const busy = retry.isPending && retry.variables === f.id;
    open.push({
      id: `idp-${f.id}`,
      tone: "warn",
      label: "Sign-in removal failed",
      text: <IdpDetail f={f} failedAgain={retry.isError && retry.variables === f.id ? errText(retry.error) : null} />,
      action: f.account_exists ? undefined : (
        <button type="button" className="adm-btn" disabled={busy} onClick={() => retry.mutate(f.id)}>
          {busy ? "Retrying…" : "Retry"}
        </button>
      ),
    });
  }

  // Settings whose stored value doesn't decode: the code reads them as off, or keeps the last value it read.
  if (config.isError || !config.data) unread.push("settings");
  for (const it of config.isError ? [] : (config.data?.items ?? [])) {
    if (!it.malformed) continue;
    open.push({
      id: `setting-${it.name}`,
      tone: "unknown",
      label: "Setting unreadable",
      text: `${it.label}: the stored value doesn't decode, so the running code doesn't use it`,
      action: <Link to="/admin/settings" className={link}>Fix</Link>,
    });
  }

  const tone: AdminTone = open.some((r) => r.tone === "bad") ? "bad" : open.length > 0 ? "warn" : unread.length > 0 ? "unknown" : "ok";
  const text = open.length > 0 ? `${open.length} open ${open.length === 1 ? "problem" : "problems"}` : unread.length > 0 ? "Nothing open found, but some of it could not be read" : "No open problems";
  return (
    <div data-admin-problems className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine
        tone={tone}
        text={text}
        detail={unread.length > 0 ? `Couldn't read: ${unread.join(", ")}.${errors.isError ? ` ${errText(errors.error)}` : ""}` : "Refreshes every 30 s. Fix a row with the action at its right."}
      />
      {open.length > 0 && (
        <Section title="Open" id="problems-open">
          <HealthRows label="Open problems" rows={open} />
        </Section>
      )}
      {clear.length > 0 && errors.data && (
        <Section title="Clear" id="problems-clear">
          <HealthRows
            label="Nothing open"
            rows={clear.map((k) => {
              const info = errorKindInfo(k.kind, errors.data!);
              return { id: `kind-${k.kind}`, tone: "ok", label: info.title, text: <span data-error-kind={k.kind}>None. {info.about}</span> };
            })}
          />
        </Section>
      )}
    </div>
  );
}

function KindDetail({ k, e, names }: { k: FleetErrorKind; e: FleetErrors; names: ReturnType<typeof useUsersByIds>["byId"] }) {
  const info = errorKindInfo(k.kind, e);
  return (
    <div data-error-kind={k.kind} className="space-y-1">
      <p className="text-xs text-[var(--adm-label)]">{info.about}</p>
      {k.reasons && k.reasons.length > 0 && (
        <ul aria-label="Reasons" className="space-y-0.5 text-xs">
          {k.reasons.map((r) => (
            <li key={r.reason}>
              <span className="tabular-nums text-[var(--adm-label)]">{r.count}×</span> {r.reason || "no reason recorded"}
            </li>
          ))}
        </ul>
      )}
      <ul aria-label="Accounts" className="flex flex-wrap gap-x-3 gap-y-1">
        {k.user_ids.map((id) => {
          const u = names.get(id);
          return (
            <li key={id}>
              <Link to={`/admin/users/${id}`} className={link}>{u ? displayName(u) : `${id.slice(0, 8)}…`}</Link>
            </li>
          );
        })}
      </ul>
      {k.count > k.user_ids.length && <p className="text-xs text-[var(--adm-label)]">{k.user_ids.length} of {k.count} shown.</p>}
    </div>
  );
}

function IdpDetail({ f, failedAgain }: { f: IdpDeleteFailure; failedAgain: string | null }): ReactNode {
  return (
    <div data-idp-failure={f.id} className="space-y-0.5">
      <div className="text-[var(--adm-ink)]">{f.username}</div>
      <div className="text-xs text-[var(--adm-label)]">
        {f.attempts} {f.attempts === 1 ? "attempt" : "attempts"} · last tried {agoFrom(f.last_tried)}
      </div>
      <div className="text-xs adm-tone-bad">{f.error}</div>
      {f.account_exists && (
        <div className="text-xs adm-tone-warn">
          This person signed in again and has a Rivolt account. Delete that account instead of retrying:{" "}
          {f.account_user_id ? (
            <Link to={`/admin/users/${f.account_user_id}`} className={link}>open {f.username}</Link>
          ) : (
            <Link to={`/admin/users?q=${encodeURIComponent(f.username)}`} className={link}>find {f.username} in Users</Link>
          )}
          .
        </div>
      )}
      {failedAgain !== null && <div role="status" className="text-xs adm-tone-warn">Still failing: {failedAgain}</div>}
    </div>
  );
}
