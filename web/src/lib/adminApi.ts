// The admin site's API calls (/api/admin/*). Kept out of lib/api.ts so the driver app's chunks don't carry them: only the
// admin page's lazy chunk imports this file. The types stay in lib/api.ts (they cost nothing at runtime).
import {
  api,
  ApiError,
  type AdminAuditPage,
  type AdminConfigHistory,
  type AdminConfigItem,
  type AdminConfigList,
  type AdminFlagsState,
  type AdminSignupCapState,
  type AdminSimRun,
  type AdminUserDetail,
  type AdminUsersPage,
  type AIPingResult,
  type AIProvider,
  type AISettings,
  type AISettingsUpdate,
  type AudienceFlag,
  type GPSSettings,
  type GPSSettingsUpdate,
  type IdpDeleteFailure,
  type RecapSettings,
  type RecapSettingsUpdate,
  type SignupRequest,
} from "./api";

export const adminApi = {
  // AI provider configuration is admin-only — the keys are install-
  // wide and the operator pays the LLM bill. Routes live under
  // /api/admin/* behind the requireAdminMW gate. Non-admins get a
  // 403 from these calls; the SPA hides the /admin route behind
  // me().role === "admin" so they don't even render the buttons.
  getAISettings: () => api.get<AISettings>("/api/admin/settings/ai"),
  updateAISettings: (patch: AISettingsUpdate) =>
    api.put<AISettings>("/api/admin/settings/ai", patch),
  // Fetch the provider's own model catalogue via its list endpoint,
  // proxied server-side so the API key never hits the browser.
  listAIModels: (provider: AIProvider) =>
    api.get<{ models: string[] }>(
      `/api/admin/settings/ai/models/${encodeURIComponent(provider)}`,
    ),
  // Smoke-test the currently configured AI provider. Sends a trivial
  // prompt and returns the reply + token usage + round-trip latency,
  // so the admin UI can confirm key/model validity without waiting
  // for a downstream feature to exercise the integration.
  pingAI: () => api.post<AIPingResult>("/api/admin/ai/ping", {}),
  // Recap settings live on a separate surface from AI provider
  // config (see RecapSettings). Same admin gating as the AI
  // endpoints because the toggle controls install-wide data egress.
  getRecapSettings: () =>
    api.get<RecapSettings>("/api/admin/settings/recap"),
  updateRecapSettings: (patch: RecapSettingsUpdate) =>
    api.put<RecapSettings>("/api/admin/settings/recap", patch),
  getGPSSettings: () =>
    api.get<GPSSettings>("/api/admin/settings/gps"),
  updateGPSSettings: (patch: GPSSettingsUpdate) =>
    api.put<GPSSettings>("/api/admin/settings/gps", patch),
  // Operational flags. GET returns both flags' state (kill switch
  // + trip planner); each PUT flips one. Admin-only on the server.
  adminFlagsGet: () => api.get<AdminFlagsState>("/api/admin/kill-switch"),
  // Preview's simulated drive and charge (the routes exist on the preview admin site only; elsewhere both answer 404).
  adminSimGet: () => api.get<{ active: AdminSimRun | null }>("/api/admin/sim"),
  adminSampleHistory: (username: string) =>
    api.post<{ from: string; before: string; drives: number; charges: number }>("/api/admin/sample-history", { username }),
  adminSimStart: (kind: "drive" | "charge") => api.post<{ active: AdminSimRun | null }>(`/api/admin/sim/${kind}`),
  adminFlagsKillPut: (paused: boolean, reason: string) =>
    api.put<AdminFlagsState>("/api/admin/kill-switch", { paused, reason }),
  adminFlagsTripPlannerPut: (enabled: boolean) =>
    api.put<{ trip_planner: { enabled: boolean; actor?: string } }>(
      "/api/admin/flags/trip-planner",
      { enabled },
    ),
  adminFlagsStatementEmailPut: (all: boolean, users: string[]) =>
    api.put<{ statement_email: AudienceFlag }>("/api/admin/flags/statement-email", { all, users }),
  adminFlagsLiveDestinationPut: (all: boolean, users: string[]) =>
    api.put<{ live_destination: AudienceFlag }>("/api/admin/flags/live-destination", { all, users }),
  adminFlagsAICallCapPut: (dailyLimit: number) =>
    api.put<{ ai_call_cap: { daily_limit: number; actor?: string } }>("/api/admin/flags/ai-call-cap", { daily_limit: dailyLimit }),
  adminConfig: () => api.get<AdminConfigList>("/api/admin/config"),
  // if_updated_at: the item's updated_at exactly as read ("" when there was no row); a 409 carries `current`.
  adminConfigFlagPut: (name: string, body: { value: unknown; if_updated_at: string; confirm?: string; revert_of?: number }) =>
    api.put<{ saved: boolean; item?: AdminConfigItem }>(`/api/admin/config/flags/${encodeURIComponent(name)}`, body),
  // The change an audit row made to a setting: the value before (what Revert proposes) and the setting now.
  adminConfigHistory: (auditID: number) => api.get<AdminConfigHistory>(`/api/admin/config/history/${auditID}`),
  // Admin audit log (newest first). `next_before` pages: pass it back as `before`.
  adminAudit: (p: { action?: string; limit?: number; before?: number; actor?: string; target_user?: string } = {}) => {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== "") q.set(k, String(v));
    const qs = q.toString();
    return api.get<AdminAuditPage>(`/api/admin/audit${qs ? `?${qs}` : ""}`);
  },
  // The admin home's health summary. Always 200; each section may be {status:"unavailable"}.
  adminHealthSummary: () => api.get<import("./adminHealth").HealthSummary>("/api/admin/health-summary"),
  adminSignupCapGet: () =>
    api.get<AdminSignupCapState>("/api/admin/signup-cap"),
  adminSignupCapPut: (limit: number) =>
    api.put<AdminSignupCapState>("/api/admin/signup-cap", { limit }),
  // Admin user management. Same gating as the AI endpoints.
  // One page of users, newest first, searched and filtered on the server (?q, ?f), or the rows of the
  // given ids. The first page also carries the filter counts.
  adminListUsers: (p: { q?: string; f?: string; limit?: number; cursor?: string; ids?: string[] } = {}) => {
    const q = new URLSearchParams();
    if (p.ids) q.set("ids", p.ids.join(","));
    if (p.q) q.set("q", p.q);
    if (p.f && p.f !== "all") q.set("f", p.f);
    if (p.limit) q.set("limit", String(p.limit));
    if (p.cursor) q.set("cursor", p.cursor);
    const qs = q.toString();
    return api.get<AdminUsersPage>(`/api/admin/users${qs ? `?${qs}` : ""}`);
  },
  // Pre-provision a user row. Auth is OIDC-only; this does NOT
  // issue a password unless the server has the IdP integration
  // configured (Kratos) — in which case the response also carries
  // a one-time `password` field that the admin must deliver
  // out-of-band before the next page reload (it is never
  // persisted on the rivolt side).
  adminCreateUser: (input: {
    email: string;
    display_name?: string;
    role: "user" | "admin";
    disabled?: boolean;
  }) =>
    api.post<{
      id: string;
      password?: string;
      idp_provisioned?: boolean;
    }>("/api/admin/users", input),
  adminSetUserRole: (id: string, role: "user" | "admin") =>
    api.post<{ ok: true }>(`/api/admin/users/${encodeURIComponent(id)}/role`, {
      role,
    }),
  // Toggles the per-user disabled flag. Disabling clears every
  // existing session on the next request (the auth middleware re-
  // checks). Server enforces last-admin / self-disable guards.
  adminSetUserDisabled: (id: string, disabled: boolean) =>
    api.post<{ ok: true }>(
      `/api/admin/users/${encodeURIComponent(id)}/disabled`,
      { disabled },
    ),
  // Deep-dive bundle for a single user, used by the admin drawer.
  // Includes identity, Rivian session state, activity rollups,
  // vehicles + telemetry recency, and signup origin.
  adminUserDetail: (id: string) =>
    api.get<AdminUserDetail>(`/api/admin/users/${encodeURIComponent(id)}`),
  // Force-prime the user's vehicles table from Rivian — used to fix
  // up accounts that connected before the eager-prime fix shipped or
  // any case where the local vehicles row drifted from the Rivian
  // account. Idempotent.
  // One audited action for an account someone else may hold: a new random password (returned once, never stored), every session and
  // remembered sign-in ended, every passkey removed, the owner emailed. Safe to run again after a partial failure (502 `incomplete`
  // names the step and carries no password).
  adminSecureUser: (id: string) =>
    api.post<{ ok: true; temporary_password: string; sessions_revoked: number; passkeys_removed: number }>(
      `/api/admin/users/${encodeURIComponent(id)}/secure`,
    ),
  adminSyncRivian: (id: string) =>
    api.post<{ ok: true; vehicle_count: number }>(
      `/api/admin/users/${encodeURIComponent(id)}/sync-rivian`,
    ),
  // Force a fresh a-sess/csrf and probe the user's Rivian session.
  // healed=true means the session was salvageable (stale csrf) and
  // needs_reauth was cleared; healed=false means the u-sess is dead
  // and the user must re-authenticate with password + OTP.
  adminRefreshRivianSession: (id: string) =>
    api.post<{ ok: boolean; healed: boolean; message: string; error?: string }>(
      `/api/admin/users/${encodeURIComponent(id)}/refresh-rivian-session`,
    ),
  adminDeleteUser: (id: string) =>
    fetch(`/api/admin/users/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }).then(async (res) => {
      const text = await res.text();
      const parsed = text ? JSON.parse(text) : null;
      if (!res.ok) throw new ApiError(res.status, parsed);
      return parsed as {
        ok: true;
        // Account deletion also removes the sign-in identity; "failed"
        // means the Rivolt account is gone but the identity remains.
        idp?: "deleted" | "failed" | "skipped";
        idp_error?: string;
      };
    }),
  adminIdpFailures: () =>
    api.get<IdpDeleteFailure[]>("/api/admin/idp-delete-failures"),
  // 200 resolved; 502 still failing; 409 the account exists again.
  adminRetryIdpFailure: (id: string) =>
    api.post<{ resolved: boolean }>(
      `/api/admin/idp-delete-failures/${encodeURIComponent(id)}/retry`,
    ),
  adminListSignupRequests: (status: "pending" | "approved" | "rejected" | "" = "pending") =>
    api.get<{ requests: SignupRequest[] }>(
      `/api/admin/signup-requests${status ? `?status=${status}` : ""}`,
    ),
  adminApproveSignupRequest: (id: string) =>
    api.post<{ request: SignupRequest; link?: string; email_sent: boolean }>(
      `/api/admin/signup-requests/${id}/approve`,
      {},
    ),
  adminRejectSignupRequest: (id: string) =>
    api.post<{ request: SignupRequest }>(`/api/admin/signup-requests/${id}/reject`, {}),
};
