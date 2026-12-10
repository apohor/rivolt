import { useQuery, useQueryClient, useMutation } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { backend, type AIProvider, type AISettings, type AISettingsUpdate, type AIPingResult, type DriveWeatherBackfillResult, type RecapSettingsUpdate, type GPSSettingsUpdate } from "../../lib/api";
import { ErrorBox, Spinner } from "../ui";
import { adminApi } from "../../lib/adminApi";

// The install-wide runtime settings the admin site edits (AI providers, recap weather, GPS thresholds). They lived in
// SettingsPage.tsx, which put them in the driver app's Settings chunk; only the admin page imports this file.

// ---------------------------------------------------------------------------
// AI providers
// ---------------------------------------------------------------------------
//
// Mirrors Caffeine's settings UX: one card per provider (OpenAI,
// Anthropic, Gemini) with an API key field and a model dropdown, plus
// a top-level picker that decides which provider is used when multiple
// keys are configured. Keys are write-only — the server reports them
// back as a boolean `has_key` and the UI renders "Key configured" when
// true, so a secret never leaves the backend.
//
// Rivolt only uses text analysis (digest, anomaly explanations, trip
// planner prose) so image / speech pipelines are omitted.

const AI_PROVIDERS: { id: AIProvider; label: string; hint: string }[] = [
  {
    id: "openai",
    label: "OpenAI",
    hint: "GPT-4o family. Paste a key starting with sk-…",
  },
  {
    id: "anthropic",
    label: "Anthropic",
    hint: "Claude family. Paste a key starting with sk-ant-…",
  },
  {
    id: "gemini",
    label: "Google Gemini",
    hint: "Gemini 2.x family. Paste a key from aistudio.google.com",
  },
];

export function AIProvidersPanel() {
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: ["ai-settings"],
    queryFn: () => adminApi.getAISettings(),
  });

  const [selected, setSelected] = useState<"" | AIProvider>("");
  const [keyDrafts, setKeyDrafts] = useState<Record<AIProvider, string>>({
    openai: "",
    anthropic: "",
    gemini: "",
  });
  const [modelDrafts, setModelDrafts] = useState<Record<AIProvider, string>>({
    openai: "",
    anthropic: "",
    gemini: "",
  });

  // Sync drafts from server state on load / after a save round-trips.
  useEffect(() => {
    if (!q.data) return;
    setSelected(q.data.provider ?? "");
    setModelDrafts({
      openai: q.data.providers.openai?.model ?? "",
      anthropic: q.data.providers.anthropic?.model ?? "",
      gemini: q.data.providers.gemini?.model ?? "",
    });
    // Never prefill keys: backend never echoes them back.
    setKeyDrafts({ openai: "", anthropic: "", gemini: "" });
  }, [q.data]);

  const mut = useMutation({
    mutationFn: (patch: AISettingsUpdate) => adminApi.updateAISettings(patch),
    onSuccess: (fresh) => {
      qc.setQueryData(["ai-settings"], fresh);
    },
  });

  if (q.isLoading) return <Spinner />;
  if (q.isError)
    return <ErrorBox title="Failed to load AI settings" detail={String(q.error)} />;
  if (!q.data) return null;

  const data: AISettings = q.data;

  return (
    <div className="space-y-5">
      <div className="space-y-2">
        <p className="text-sm text-neutral-400">
          Rivolt uses an external LLM only for optional features (weekly digest,
          anomaly explanations, trip planner). Vehicle data never leaves the
          backend except for the specific prompt you invoke.
        </p>
        <div className="flex items-center gap-3 text-sm">
          <label htmlFor="ai-provider" className="text-neutral-400">
            Active provider
          </label>
          <select
            id="ai-provider"
            className="bg-neutral-900 border border-neutral-700 rounded-sm px-2 py-1 text-neutral-100"
            value={selected}
            onChange={(e) => {
              const v = e.target.value as "" | AIProvider;
              setSelected(v);
              mut.mutate({ provider: v });
            }}
          >
            <option value="">Auto (first configured)</option>
            <option value="openai">OpenAI</option>
            <option value="anthropic">Anthropic</option>
            <option value="gemini">Google Gemini</option>
          </select>
          <span
            className={[
              "text-xs px-2 py-0.5 rounded-full border",
              data.ready
                ? "border-emerald-600/40 text-emerald-300 bg-emerald-950/40"
                : "border-neutral-700 text-neutral-400",
            ].join(" ")}
          >
            {data.ready
              ? data.effective_model
                ? `Ready · ${data.effective_model}`
                : "Ready"
              : "Not configured"}
          </span>
          {data.ready ? <AIPingButton /> : null}
        </div>
      </div>

      <div className="grid gap-3 md:grid-cols-3">
        {AI_PROVIDERS.map((p) => (
          <ProviderCard
            key={p.id}
            meta={p}
            info={data.providers[p.id]}
            isActive={data.effective_provider === p.id}
            keyDraft={keyDrafts[p.id]}
            modelDraft={modelDrafts[p.id]}
            onKeyDraftChange={(v) =>
              setKeyDrafts((prev) => ({ ...prev, [p.id]: v }))
            }
            onModelDraftChange={(v) =>
              setModelDrafts((prev) => ({ ...prev, [p.id]: v }))
            }
            onSave={(patch) => {
              mut.mutate(patch);
              setKeyDrafts((prev) => ({ ...prev, [p.id]: "" }));
            }}
            onClearKey={() => {
              const patch: AISettingsUpdate = {};
              patch[`${p.id}_api_key` as keyof AISettingsUpdate] = "" as never;
              mut.mutate(patch);
            }}
            saving={mut.isPending}
          />
        ))}
      </div>

      {mut.isError && (
        <ErrorBox title="Save failed" detail={String(mut.error)} />
      )}
    </div>
  );
}

// RecapWeatherPanel owns the single opt-in toggle that lets the
// recap path (and the bulk backfill button below it) hit Open-Meteo
// with each trip's coarse start coords. Lives on its own
// /api/admin/settings/recap surface so it can't be confused for an
// AI-provider config knob.
//
// The backfill button is gated on the toggle: enabling it doesn't
// auto-enrich existing drives, so without an explicit one-shot the
// archive would stay weatherless until each drive's recap is
// (re)generated. Polls the backfill endpoint, which processes a
// bounded batch per call, until `remaining === 0`.
export function RecapWeatherPanel() {
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: ["recap-settings"],
    queryFn: () => adminApi.getRecapSettings(),
  });
  const mut = useMutation({
    mutationFn: (patch: RecapSettingsUpdate) =>
      adminApi.updateRecapSettings(patch),
    onSuccess: (fresh) => qc.setQueryData(["recap-settings"], fresh),
  });

  // Backfill progress accumulates across polls. We keep the totals
  // in component state rather than a query because the backfill is
  // a sequence of POSTs, not a single fetch — react-query's normal
  // caching shape doesn't fit.
  const [backfill, setBackfill] = useState<{
    running: boolean;
    processed: number;
    succeeded: number;
    failed: number;
    remaining: number | null;
    error: string | null;
    done: boolean;
  }>({
    running: false,
    processed: 0,
    succeeded: 0,
    failed: 0,
    remaining: null,
    error: null,
    done: false,
  });
  // Cancel flag so a click on "Stop" interrupts the loop without
  // awaiting whatever request is currently in flight.
  const cancelRef = useRef(false);

  async function runBackfill() {
    cancelRef.current = false;
    setBackfill({
      running: true,
      processed: 0,
      succeeded: 0,
      failed: 0,
      remaining: null,
      error: null,
      done: false,
    });
    try {
      // Hard ceiling on iterations so a runaway loop (server bug,
      // misreporting `remaining`) can't hammer Open-Meteo forever.
      // Server batch is 25, ceiling = 200 iterations -> 5000 drives.
      // Past that the user can click again.
      for (let i = 0; i < 200; i++) {
        if (cancelRef.current) break;
        const res: DriveWeatherBackfillResult =
          await backend.backfillDriveWeather();
        if (res.disabled) {
          setBackfill((prev) => ({
            ...prev,
            running: false,
            done: true,
            error:
              "Recap weather is disabled. Enable the toggle above and try again.",
          }));
          return;
        }
        setBackfill((prev) => ({
          ...prev,
          processed: prev.processed + res.processed,
          succeeded: prev.succeeded + res.succeeded,
          failed: prev.failed + res.failed,
          remaining: res.remaining,
        }));
        if (res.remaining === 0 || res.processed === 0) break;
      }
      setBackfill((prev) => ({ ...prev, running: false, done: true }));
    } catch (err) {
      setBackfill((prev) => ({
        ...prev,
        running: false,
        error: String(err),
      }));
    }
  }

  if (q.isLoading) return <Spinner />;
  if (q.isError)
    return (
      <ErrorBox
        title="Failed to load recap settings"
        detail={String(q.error)}
      />
    );
  if (!q.data) return null;

  const enabled = q.data.weather_enabled;

  return (
    <div className="space-y-4">
      <p className="text-sm text-neutral-400 max-w-2xl">
        Trip recaps can include the temperature, wind, and precipitation at
        each drive's start so the model can attribute efficiency swings to
        weather instead of inventing the comparison. Enabling this sends
        each drive's start coordinates (rounded to ~11&nbsp;km) and the
        starting hour to Open-Meteo. Off by default.
      </p>
      <label className="flex items-start gap-2 text-sm text-neutral-300 max-w-xl">
        <input
          type="checkbox"
          className="mt-1 accent-emerald-500"
          checked={enabled}
          disabled={mut.isPending}
          onChange={(e) =>
            mut.mutate({ weather_enabled: e.target.checked })
          }
        />
        <span>
          <span className="font-medium text-neutral-200">
            Enrich recaps with weather
          </span>
          <span className="block text-xs text-neutral-500">
            Per-trip lookup happens lazily when a recap is generated. Use
            the backfill below to enrich the existing archive in one go.
          </span>
        </span>
      </label>

      <div className="space-y-2">
        <div className="flex items-center gap-3">
          <button
            type="button"
            onClick={runBackfill}
            disabled={!enabled || backfill.running}
            className="text-sm px-3 py-1 rounded-sm border border-emerald-600/40 text-emerald-300 hover:bg-emerald-950/40 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {backfill.running
              ? "Backfilling…"
              : "Backfill weather for historical drives"}
          </button>
          {backfill.running && (
            <button
              type="button"
              onClick={() => {
                cancelRef.current = true;
              }}
              className="text-xs px-2 py-0.5 rounded-full border border-neutral-700 text-neutral-300 hover:bg-neutral-800"
            >
              Stop
            </button>
          )}
        </div>
        {!enabled && (
          <p className="text-xs text-neutral-500">
            Enable the toggle first; backfill calls the same Open-Meteo
            endpoint and is blocked while the feature is off.
          </p>
        )}
        {(backfill.running || backfill.done || backfill.error) && (
          <div className="text-xs text-neutral-400 space-y-0.5">
            <div>
              Processed: {backfill.processed} · Succeeded:{" "}
              <span className="text-emerald-400">{backfill.succeeded}</span>
              {backfill.failed > 0 ? (
                <>
                  {" "}
                  · Failed:{" "}
                  <span className="text-amber-400">{backfill.failed}</span>
                </>
              ) : null}
              {backfill.remaining !== null ? (
                <> · Remaining: {backfill.remaining}</>
              ) : null}
            </div>
            {backfill.done && !backfill.error && (
              <div className="text-emerald-400">Backfill complete.</div>
            )}
            {backfill.error && (
              <div className="text-amber-400">{backfill.error}</div>
            )}
          </div>
        )}
      </div>

      {mut.isError && (
        <ErrorBox title="Save failed" detail={String(mut.error)} />
      )}
    </div>
  );
}

// GPSAccuracyPanel exposes the three thresholds the drive detail page
// uses to decide whether to render the "Low GPS accuracy" pill.
// Stored install-wide so a fleet operator can tune for their noise
// floor without a redeploy. Defaults: 40% missing fixes, 5 min stale
// fix age, 2 implausible jumps.
export function GPSAccuracyPanel() {
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: ["gps-settings"],
    queryFn: () => adminApi.getGPSSettings(),
  });
  const mut = useMutation({
    mutationFn: (patch: GPSSettingsUpdate) => adminApi.updateGPSSettings(patch),
    onSuccess: (fresh) => qc.setQueryData(["gps-settings"], fresh),
  });

  // Local edit state so the user can type without each keystroke
  // firing a PUT. Committed on blur or on Apply.
  const [missingPctStr, setMissingPctStr] = useState("");
  const [staleSecStr, setStaleSecStr] = useState("");
  const [jumpCountStr, setJumpCountStr] = useState("");
  useEffect(() => {
    if (q.data) {
      setMissingPctStr(String(Math.round(q.data.missing_pct * 100)));
      setStaleSecStr(String(q.data.stale_sec));
      setJumpCountStr(String(q.data.jump_count));
    }
  }, [q.data]);

  if (q.isLoading) return <Spinner />;
  if (q.isError)
    return (
      <ErrorBox
        title="Failed to load GPS settings"
        detail={String(q.error)}
      />
    );
  if (!q.data) return null;

  const apply = () => {
    const pct = Number(missingPctStr);
    const sec = Number(staleSecStr);
    const jumps = Number(jumpCountStr);
    if (!Number.isFinite(pct) || !Number.isFinite(sec) || !Number.isFinite(jumps)) return;
    mut.mutate({
      missing_pct: pct / 100,
      stale_sec: Math.max(0, Math.trunc(sec)),
      jump_count: Math.max(1, Math.trunc(jumps)),
    });
  };

  return (
    <div className="space-y-4">
      <p className="text-sm text-neutral-400 max-w-2xl">
        Thresholds for the &quot;Low GPS accuracy&quot; pill on the drive detail
        page. The pill fires when any of these is exceeded: percentage of
        samples with no fix, max stale-fix age, or count of implausible
        spatial jumps (&gt; 0.5&nbsp;mi at &gt; 150&nbsp;mph).
      </p>
      <div className="grid max-w-2xl grid-cols-1 gap-3 sm:grid-cols-3">
        <label className="flex flex-col gap-1 text-sm">
          <span className="text-neutral-400">Missing-fix %</span>
          <input
            type="number"
            min={0}
            max={100}
            value={missingPctStr}
            onChange={(e) => setMissingPctStr(e.target.value)}
            className="rounded-md border border-neutral-700 bg-neutral-900 px-3 py-2 text-neutral-100 focus:border-neutral-500 focus:outline-hidden"
          />
          <span className="text-xs text-neutral-600">flag when &gt; this</span>
        </label>
        <label className="flex flex-col gap-1 text-sm">
          <span className="text-neutral-400">Stale-fix seconds</span>
          <input
            type="number"
            min={0}
            value={staleSecStr}
            onChange={(e) => setStaleSecStr(e.target.value)}
            className="rounded-md border border-neutral-700 bg-neutral-900 px-3 py-2 text-neutral-100 focus:border-neutral-500 focus:outline-hidden"
          />
          <span className="text-xs text-neutral-600">flag when max age &gt; this</span>
        </label>
        <label className="flex flex-col gap-1 text-sm">
          <span className="text-neutral-400">Jump count</span>
          <input
            type="number"
            min={1}
            value={jumpCountStr}
            onChange={(e) => setJumpCountStr(e.target.value)}
            className="rounded-md border border-neutral-700 bg-neutral-900 px-3 py-2 text-neutral-100 focus:border-neutral-500 focus:outline-hidden"
          />
          <span className="text-xs text-neutral-600">flag when ≥ this many</span>
        </label>
      </div>
      <div className="flex items-center gap-3">
        <button
          type="button"
          onClick={apply}
          disabled={mut.isPending}
          className="rounded-md bg-emerald-700 px-4 py-2 text-sm font-medium text-emerald-50 hover:bg-emerald-800 disabled:bg-neutral-800 disabled:text-neutral-500"
        >
          {mut.isPending ? "Saving…" : "Apply"}
        </button>
        {mut.isSuccess && (
          <span className="text-xs text-emerald-400">Saved · reload the drive page to see the new behavior</span>
        )}
        {mut.isError && (
          <span className="text-xs text-rose-400">{String(mut.error)}</span>
        )}
      </div>
    </div>
  );
}

// AIPingButton sends a trivial prompt to the active provider and
// surfaces the reply + latency + token usage. Purpose is strictly
// diagnostic: confirm the key/model pair produces a 200 from the
// provider so the operator doesn't have to wait for a real feature
// (digest, anomaly, etc.) to exercise the integration.
//
// Error surface is deliberately verbose — a wrong key or a model the
// account doesn't have access to are the two most common failures,
// and both come back with useful messages from the provider. We
// bubble the raw error through so the operator can self-diagnose.
function AIPingButton() {
  const [result, setResult] = useState<AIPingResult | null>(null);
  const mut = useMutation({
    mutationFn: () => adminApi.pingAI(),
    onSuccess: (r) => setResult(r),
    onError: () => setResult(null),
  });
  return (
    <div className="flex flex-col gap-1">
      <button
        type="button"
        onClick={() => mut.mutate()}
        disabled={mut.isPending}
        className="text-xs px-2 py-0.5 rounded-full border border-emerald-600/40 text-emerald-300 hover:bg-emerald-950/40 disabled:opacity-50"
      >
        {mut.isPending ? "Testing…" : "Test provider"}
      </button>
      {mut.isSuccess && result ? (
        <div className="text-[11px] text-neutral-400 max-w-md">
          <div className="text-emerald-300">{result.reply || "(empty reply)"}</div>
          <div className="mt-0.5 tabular-nums text-neutral-500">
            {result.latency_ms} ms · {result.input_tokens}→{result.output_tokens} tokens
          </div>
        </div>
      ) : null}
      {mut.isError ? (
        <div className="text-[11px] text-red-400/80 max-w-md">
          {String(mut.error)}
        </div>
      ) : null}
    </div>
  );
}

// ProviderCard renders one OpenAI/Anthropic/Gemini tile. It owns the
// model-list query so the fetch only kicks off once the provider has
// a stored key (the list endpoint proxies the provider's own catalogue
// API using the stored credential). When the list is unavailable — no
// key, provider offline, or the endpoint returned an error — the field
// degrades to free-text so the user can still type a model ID by hand.
function ProviderCard({
  meta,
  info,
  isActive,
  keyDraft,
  modelDraft,
  onKeyDraftChange,
  onModelDraftChange,
  onSave,
  onClearKey,
  saving,
}: {
  meta: (typeof AI_PROVIDERS)[number];
  info: { model: string; has_key: boolean } | undefined;
  isActive: boolean;
  keyDraft: string;
  modelDraft: string;
  onKeyDraftChange: (v: string) => void;
  onModelDraftChange: (v: string) => void;
  onSave: (patch: AISettingsUpdate) => void;
  onClearKey: () => void;
  saving: boolean;
}) {
  const models = useQuery({
    queryKey: ["ai-models", meta.id, info?.has_key ? "keyed" : "nokey"],
    queryFn: () => adminApi.listAIModels(meta.id),
    // Only hit the provider's list endpoint when a key is actually
    // stored; otherwise the backend would return 400 and we'd render
    // a spurious error state.
    enabled: !!info?.has_key,
    staleTime: 10 * 60_000,
    retry: 1,
  });
  const list = models.data?.models ?? [];
  const effectiveModel = modelDraft || info?.model || "";
  const currentInList = modelDraft && list.includes(modelDraft);
  // Free-text fallback applies when the list is empty (loading, no
  // key, or fetch failed) OR when the user already typed a model that
  // doesn't appear in the catalogue (e.g. a preview model the list
  // endpoint hasn't caught up to).
  const useFreeText =
    !info?.has_key || list.length === 0 || (modelDraft !== "" && !currentInList);
  return (
    <div
      className={[
        "rounded-lg border p-3 space-y-2",
        isActive
          ? "border-emerald-600/50 bg-emerald-950/20"
          : "border-neutral-800 bg-neutral-900/40",
      ].join(" ")}
    >
      <div className="flex items-center justify-between">
        <div className="font-medium text-neutral-100">{meta.label}</div>
        <span
          className={[
            "text-xs px-2 py-0.5 rounded-full border",
            info?.has_key
              ? "border-emerald-600/40 text-emerald-300"
              : "border-neutral-700 text-neutral-500",
          ].join(" ")}
        >
          {info?.has_key ? "Key set" : "No key"}
        </span>
      </div>
      <p className="text-xs text-neutral-500">{meta.hint}</p>

      <label className="block text-xs text-neutral-400">
        API key
        <input
          type="password"
          autoComplete="off"
          placeholder={info?.has_key ? "••••••••  (replace to update)" : "paste key"}
          value={keyDraft}
          onChange={(e) => onKeyDraftChange(e.target.value)}
          className="mt-1 w-full bg-neutral-950 border border-neutral-700 rounded-sm px-2 py-1 text-sm text-neutral-100 font-mono"
        />
      </label>

      <label className="block text-xs text-neutral-400">
        <span className="flex items-center justify-between">
          <span>Model</span>
          {info?.has_key && (
            <span className="text-[11px] text-neutral-600">
              {models.isLoading
                ? "loading catalogue…"
                : models.isError
                  ? "catalogue unavailable — free-text"
                  : list.length > 0
                    ? `${list.length} models`
                    : ""}
            </span>
          )}
        </span>
        {useFreeText ? (
          <input
            type="text"
            placeholder={info?.model || "provider default"}
            value={modelDraft}
            onChange={(e) => onModelDraftChange(e.target.value)}
            className="mt-1 w-full bg-neutral-950 border border-neutral-700 rounded-sm px-2 py-1 text-sm text-neutral-100 font-mono"
          />
        ) : (
          <select
            value={modelDraft || info?.model || ""}
            onChange={(e) => onModelDraftChange(e.target.value)}
            className="mt-1 w-full bg-neutral-950 border border-neutral-700 rounded-sm px-2 py-1 text-sm text-neutral-100 font-mono"
          >
            <option value="">provider default</option>
            {list.map((m) => (
              <option key={m} value={m}>
                {m}
              </option>
            ))}
          </select>
        )}
      </label>

      <div className="flex flex-wrap gap-2 pt-1">
        <button
          type="button"
          disabled={saving}
          onClick={() => {
            const patch: AISettingsUpdate = {};
            if (keyDraft.trim().length > 0) {
              patch[`${meta.id}_api_key` as keyof AISettingsUpdate] =
                keyDraft.trim() as never;
            }
            if (modelDraft !== (info?.model ?? "")) {
              patch[`${meta.id}_model` as keyof AISettingsUpdate] =
                modelDraft as never;
            }
            if (Object.keys(patch).length === 0) return;
            onSave(patch);
          }}
          className="text-xs px-2 py-1 rounded-sm border border-emerald-700 bg-emerald-800/40 text-emerald-100 hover:bg-emerald-700/50 disabled:opacity-50"
        >
          Save
        </button>
        {info?.has_key && (
          <button
            type="button"
            disabled={saving}
            onClick={() => {
              if (!window.confirm(`Remove the ${meta.label} API key from Rivolt?`))
                return;
              onClearKey();
            }}
            className="text-xs px-2 py-1 rounded-sm border border-neutral-700 text-neutral-300 hover:bg-neutral-800"
          >
            Clear key
          </button>
        )}
      </div>

      {effectiveModel && (
        <div className="text-[11px] text-neutral-500">
          Using model: <span className="font-mono">{effectiveModel}</span>
        </div>
      )}
    </div>
  );
}

