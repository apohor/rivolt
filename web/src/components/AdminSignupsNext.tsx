import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SignupRequest } from "../lib/api";
import { agoFrom } from "../lib/adminFormat";
import { ErrorBox, Spinner } from "./ui";
import { Section, StatusLine, type AdminTone } from "./admin/kit";
import { adminApi } from "../lib/adminApi";

// People › Signups in the /dr page's shape: a status line (requests waiting, or the cap reached), the cap with its usage,
// then the queue with approve and reject one click away. The cap itself is a registry setting, changed on Settings ›
// Runtime like every other one. Readable at phone width: the table scrolls inside its own box.
const FILTERS = ["pending", "approved", "rejected", ""] as const;
type Filter = (typeof FILTERS)[number];
const CAP_EDIT = "/admin/settings?edit=signup_cap";
const link = "text-[var(--adm-act)] underline-offset-2 hover:underline";

export function SignupsNext() {
  const cap = useQuery({ queryKey: ["admin", "signup-cap"], queryFn: adminApi.adminSignupCapGet, refetchInterval: 30_000, retry: 0 });
  const pending = useQuery({ queryKey: ["admin", "signup-requests", "pending"], queryFn: () => adminApi.adminListSignupRequests("pending"), refetchInterval: 30_000, retry: 0 });
  const n = pending.data?.requests.length;
  const c = cap.data;
  const full = !!c && (c.signup_cap.limit === 0 || c.used >= c.signup_cap.limit);
  const line: { tone: AdminTone; text: string; detail?: string } =
    pending.isError || cap.isError
      ? { tone: "unknown", text: `Couldn't read ${pending.isError ? "the waiting requests" : "the signup cap"}`, detail: String(((pending.error ?? cap.error) as Error | null)?.message ?? "") }
      : n === undefined || !c
        ? { tone: "unknown", text: "Checking signups…" }
        : n > 0
          ? { tone: "warn", text: `${n} ${n === 1 ? "signup is" : "signups are"} waiting`, detail: full ? "The signup cap is reached as well." : undefined }
          : full
            ? { tone: "warn", text: c.signup_cap.limit === 0 ? "Signups are closed" : "The signup cap is reached", detail: "New signups are blocked until the cap is raised." }
            : { tone: "ok", text: "No signups waiting", detail: `${Math.max(0, c.signup_cap.limit - c.used)} of ${c.signup_cap.limit} seats left.` };
  return (
    <div data-admin-signups className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine tone={line.tone} text={line.text} detail={line.detail}>
        {line.tone === "warn" && !n && full && (
          <Link to={CAP_EDIT} className="adm-btn" data-kind="main">
            Change the cap
          </Link>
        )}
      </StatusLine>
      <CapCard />
      <Queue />
    </div>
  );
}

function CapCard() {
  const cap = useQuery({ queryKey: ["admin", "signup-cap"], queryFn: adminApi.adminSignupCapGet, refetchInterval: 30_000, retry: 0 });
  if (cap.isLoading) return <Spinner />;
  if (cap.isError) return null; // the status line says so
  const limit = cap.data!.signup_cap.limit;
  const used = cap.data!.used;
  const left = Math.max(0, limit - used);
  const pct = limit > 0 ? Math.min(100, Math.round((used / limit) * 100)) : 100;
  const full = limit === 0 || left === 0;
  return (
    <Section title="Signup cap" id="signups-cap">
      <div className="adm-card space-y-3 text-sm">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <div data-cap-usage className="text-lg font-semibold tabular-nums text-[var(--adm-ink)]">
            {used} / {limit} <span className="text-sm font-normal text-[var(--adm-dim)]">accounts</span>
          </div>
          <div className={`text-sm ${full ? "font-medium adm-tone-warn" : ""}`}>
            {limit === 0 ? "Closed: no new signups" : full ? "Full: new signups are blocked" : `${left} seat${left === 1 ? "" : "s"} left`}
          </div>
        </div>
        <div
          role="progressbar"
          aria-label="Accounts against the signup cap"
          aria-valuemin={0}
          aria-valuemax={limit}
          aria-valuenow={Math.min(used, limit)}
          className="h-2.5 rounded-full bg-[var(--adm-line)]"
        >
          <div className="h-full rounded-full" style={{ width: `${pct}%`, background: full ? "var(--adm-warn)" : "var(--adm-fill)" }} />
        </div>
        <p className="text-xs text-[var(--adm-dim)]">
          New signups stop once accounts reach the cap; people already on the system can always sign back in. 0 closes signups.{" "}
          <Link to={CAP_EDIT} className={link}>Change the cap</Link> on Settings, where every change is reviewed and recorded.
        </p>
      </div>
    </Section>
  );
}

function Queue() {
  const qc = useQueryClient();
  const [filter, setFilter] = useState<Filter>("pending");
  const [approved, setApproved] = useState<{ email: string; link: string; sent: boolean } | null>(null);
  const list = useQuery({ queryKey: ["admin", "signup-requests", filter], queryFn: () => adminApi.adminListSignupRequests(filter) });
  const pendingCount = useQuery({ queryKey: ["admin", "signup-requests", "pending"], queryFn: () => adminApi.adminListSignupRequests("pending") });
  const approve = useMutation({
    mutationFn: (id: string) => adminApi.adminApproveSignupRequest(id),
    onSuccess: (data) => {
      qc.invalidateQueries({ queryKey: ["admin", "signup-requests"] });
      qc.invalidateQueries({ queryKey: ["admin", "signup-cap"] });
      if (data.link) setApproved({ email: data.request.email, link: data.link, sent: data.email_sent });
    },
  });
  const reject = useMutation({
    mutationFn: (id: string) => adminApi.adminRejectSignupRequest(id),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["admin", "signup-requests"] }),
  });
  const busy = approve.isPending || reject.isPending;
  const nPending = pendingCount.data?.requests.length;
  return (
    <Section title="Signup requests" id="signups-queue">
      <div className="space-y-3">
        <div role="group" aria-label="Filter requests" className="flex flex-wrap gap-1.5">
          {FILTERS.map((s) => (
            <button
              key={s || "all"}
              type="button"
              aria-pressed={filter === s}
              onClick={() => setFilter(s)}
              className="adm-chip adm-filter"
            >
              {s || "all"}
              {s === "pending" && nPending !== undefined && <span className="ml-1 tabular-nums text-[var(--adm-dim)]">{nPending}</span>}
            </button>
          ))}
        </div>

        {approved && (
          <div role="status" className="adm-card text-xs">
            <div className="flex items-center justify-between gap-2">
              <span className="adm-tone-ok">Approved {approved.email}{approved.sent ? ": email sent" : ": email failed, copy the link below"}</span>
              <button type="button" onClick={() => setApproved(null)} className="text-[var(--adm-text)] underline underline-offset-2">Dismiss</button>
            </div>
            <div className="mt-1 flex items-center justify-between gap-2">
              <code className="break-all font-mono text-[var(--adm-ink)]">{approved.link}</code>
              <button type="button" onClick={() => void navigator.clipboard.writeText(approved.link)} className="shrink-0 text-[var(--adm-text)] underline underline-offset-2">Copy</button>
            </div>
          </div>
        )}

        {list.isLoading && <Spinner />}
        {list.isError && <ErrorBox title="Failed to load signup requests" />}
        {list.data && (
          list.data.requests.length === 0 ? (
            <p className="text-sm text-[var(--adm-dim)]">No signup requests in this view.</p>
          ) : (
            <div className="adm-card overflow-x-auto !p-0">
              <table className="w-full min-w-[560px] text-sm">
                <thead className="text-left text-xs text-[var(--adm-dim)]">
                  <tr>
                    <th scope="col" className="px-3 py-2">Email</th>
                    <th scope="col" className="px-3 py-2">Message</th>
                    <th scope="col" className="px-3 py-2">Requested</th>
                    <th scope="col" className="px-3 py-2">Status</th>
                    <th scope="col" className="px-3 py-2 text-right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {list.data.requests.map((r) => <Row key={r.id} r={r} busy={busy} onApprove={() => approve.mutate(r.id)} onReject={() => reject.mutate(r.id)} />)}
                </tbody>
              </table>
            </div>
          )
        )}
        {(approve.isError || reject.isError) && (
          <p role="alert" className="text-xs adm-tone-bad">{String(((approve.error ?? reject.error) as Error).message)}</p>
        )}
      </div>
    </Section>
  );
}

function Row({ r, busy, onApprove, onReject }: { r: SignupRequest; busy: boolean; onApprove: () => void; onReject: () => void }) {
  const tone = r.status === "approved" ? "adm-tone-ok" : r.status === "rejected" ? "adm-tone-bad" : "adm-tone-warn";
  const token = !r.signup_token ? null : r.token_used_at ? "signed up" : r.token_expires_at && Date.parse(r.token_expires_at) < Date.now() ? "link expired" : "link sent";
  return (
    <tr data-signup-row={r.id} className="border-t border-[var(--adm-line)] align-top">
      <td className="break-all px-3 py-2 font-mono text-xs text-[var(--adm-ink)]">{r.email}</td>
      <td className="whitespace-pre-wrap px-3 py-2 text-[var(--adm-text)]">{r.message || <span className="text-[var(--adm-label)]">—</span>}</td>
      <td className="px-3 py-2 text-xs text-[var(--adm-dim)]" title={r.requested_at}>{agoFrom(r.requested_at)}</td>
      <td className="px-3 py-2">
        <span className={tone}>{r.status}</span>
        {token && <div className="text-xs text-[var(--adm-dim)]">{token}</div>}
      </td>
      <td className="px-3 py-2 text-right">
        {r.status === "pending" ? (
          <div className="inline-flex gap-1.5">
            <button type="button" disabled={busy} aria-label={`Approve ${r.email}`} onClick={onApprove} className="adm-btn" data-kind="main">Approve</button>
            <button type="button" disabled={busy} aria-label={`Reject ${r.email}`} onClick={onReject} className="adm-btn">Reject</button>
          </div>
        ) : (
          <span className="text-xs text-[var(--adm-label)]">decided</span>
        )}
      </td>
    </tr>
  );
}
