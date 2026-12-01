import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ApiError, backend } from "../lib/api";
import { discoveryStateOf, discoveryView } from "../lib/vehicleDiscovery";
import { useDemoEnabled, useDesignPreview } from "../lib/config";
import { AuthorizedDriverNote, NO_VEHICLE_CAUSE, NO_VEHICLE_MAIN_ACCOUNT, RivianAccountPanel } from "./RivianAccountPanel";
import { useMarkConnectPromptShown } from "../lib/connectPromptShown";
import { Card } from "./ui";
import { CONNECT_TRUST_LINE, ConnectTrustLines } from "./ConnectTrustLines";

// ConnectRivianPrompt is a top-of-page CTA shown on every page that's
// empty until Rivolt is recording a vehicle (Overview, Drives, Charges,
// Plan). Replaces the "blank dashboard looks broken" first-time-user
// state. Two cases:
//
//   - No Rivian session: connect.
//   - Connected, but the account has no vehicles: the sign-in worked
//     yet nothing will ever record (usually an unaccepted Authorized
//     Driver invite). Without this the page just stayed blank.
//
// `inline` renders the sign-in form right in the card instead of
// linking to Settings. The Overview uses it: it's where skipped
// onboarding and the finish-setup emails land, and every extra hop
// between "I'm ready" and the password field loses people.
//
// Self-contained: it owns its own rivianStatus query (cheap, shared
// with the layout's StatusPill via react-query's cache so we don't
// re-hit the endpoint).
export default function ConnectRivianPrompt({
  context,
  inline = false,
  compact = false,
}: {
  // Page-specific phrase appended to the headline. Keep it short.
  context?: string;
  inline?: boolean;
  // A strip, not a card: one line and the button, no trust paragraph or sample card. The planner uses it so the form stays on the first screen.
  compact?: boolean;
}) {
  const demoEnabled = useDemoEnabled();
  const signupV2 = useDesignPreview("signup_v2");
  const status = useQuery({
    queryKey: ["rivian", "status"],
    queryFn: () => backend.rivianStatus(),
    staleTime: 30_000,
  });
  const authenticated = !!status.data?.authenticated;
  const owned = useQuery({
    queryKey: ["vehicles", "owned"],
    queryFn: () => backend.listOwnedVehicles(),
    enabled: authenticated,
  });
  const noVehicles =
    authenticated && !!owned.data && owned.data.vehicles.length === 0;
  // With the server's discovery on, it says why there is no vehicle yet: looking, none, or Rivian needs a new sign-in (that one first). While it looks the
  // page asks again every 30 s, and a vehicle that turns up takes the card away.
  const discovery = useQuery({
    queryKey: ["vehicles", "discovery"],
    queryFn: () => backend.vehicleDiscovery(),
    enabled: noVehicles,
    retry: false,
    refetchInterval: (q) => (discoveryStateOf(q.state.data, q.state.error instanceof ApiError ? q.state.error.status : undefined) === "looking" ? 30_000 : false),
  });
  const dstate = discoveryStateOf(discovery.data, discovery.error instanceof ApiError ? discovery.error.status : undefined);
  const dview = noVehicles ? discoveryView(dstate) : null;
  useEffect(() => {
    if (dstate === "found") void owned.refetch();
  }, [dstate]); // eslint-disable-line react-hooks/exhaustive-deps
  // The connect state under signup_v2 (a truckless, signed-out-of-Rivian account): the banner above says nothing more than this card does.
  useMarkConnectPromptShown((signupV2 || compact) && !!status.data?.enabled && !authenticated);
  if (status.isLoading || !status.data || !status.data.enabled) return null;
  if (authenticated && !noVehicles) return null;
  if (dview) {
    return (
      <Card>
        <div data-discovery={dview.kind} className="flex flex-wrap items-center gap-4">
          <div className="flex-1 min-w-[200px]">
            <h2 className="text-base font-semibold text-neutral-100">{dview.title}</h2>
            <p className="mt-1 text-sm text-neutral-400">{dview.body}</p>
            {dview.kind === "none" && (
              <p className="mt-1 text-sm text-neutral-400">
                {NO_VEHICLE_CAUSE} <strong className="text-neutral-200">Check again</strong> in Settings. {NO_VEHICLE_MAIN_ACCOUNT}
              </p>
            )}
          </div>
          {dview.kind !== "looking" && (
            <Link
              to="/settings?tab=account#rivian"
              className="shrink-0 rounded-md bg-emerald-600 px-4 py-2 text-sm font-semibold text-white transition hover:bg-emerald-500"
            >
              {dview.action}
            </Link>
          )}
        </div>
      </Card>
    );
  }

  const headline = noVehicles
    ? "Connected, but no vehicles found"
    : "Connect your Rivian to get started";
  const blurb = noVehicles
    ? "Your Rivian sign-in worked, but that account doesn't list a vehicle yet, so there's nothing to record."
    : CONNECT_TRUST_LINE;

  if (compact && !noVehicles) {
    return (
      <div data-connect-strip className="mb-3 flex items-center justify-between gap-3 rounded-lg border border-neutral-800 bg-neutral-900/60 px-3 py-2">
        <div className="min-w-0 text-sm">
          <span className="font-semibold text-neutral-100">Connect your Rivian</span>
          {context && <span className="text-neutral-400"> {context}</span>}
        </div>
        <Link
          to="/settings?tab=account#rivian"
          className="shrink-0 rounded-md bg-emerald-600 px-3 py-1.5 text-sm font-semibold text-white transition hover:bg-emerald-500"
        >
          Connect Rivian
        </Link>
      </div>
    );
  }

  // signup_v2: the short card. The Now card is the one form (the same as the onboarding step); the other pages' prompt is a title, one line and a
  // button. The sample truck is inside the form, so there is no second link to it.
  if (signupV2 && !noVehicles) {
    if (inline) {
      return (
        <Card>
          <div className="max-w-md">
            <RivianAccountPanel v2 />
          </div>
        </Card>
      );
    }
    return (
      <Card>
        <div className="flex flex-wrap items-center gap-4">
          <div className="min-w-[200px] flex-1">
            <h2 className="text-base font-semibold text-neutral-100">Connect your Rivian</h2>
            {context && <p className="mt-1 text-sm text-neutral-400">{context}</p>}
          </div>
          <Link
            to="/settings?tab=account#rivian"
            className="shrink-0 rounded-md bg-emerald-600 px-4 py-2 text-sm font-semibold text-white transition hover:bg-emerald-500"
          >
            Connect Rivian
          </Link>
        </div>
      </Card>
    );
  }

  if (inline) {
    return (
      <Card>
        {/* When connected with no vehicles, the panel's own warning
            (with "Check again") says it all - no second headline. */}
        <div className="max-w-md space-y-3">
          {!noVehicles && (
            <div>
              <h2 className="text-base font-semibold text-neutral-100">
                {headline}
              </h2>
              <ConnectTrustLines className="mt-1 text-sm text-neutral-400" />
              {context && <p className="mt-1 text-sm text-neutral-500">{context}</p>}
            </div>
          )}
          <RivianAccountPanel />
          {!noVehicles && <AuthorizedDriverNote />}
        </div>
      </Card>
    );
  }

  return (
    <Card>
      <div data-discovery={noVehicles ? "legacy" : undefined} className="flex flex-wrap items-center gap-4">
        <div className="flex-1 min-w-[200px]">
          <h2 className="text-base font-semibold text-neutral-100">
            {headline}
          </h2>
          <p className="mt-1 text-sm text-neutral-400">
            {blurb}{" "}
            {context && !noVehicles && (
              <span className="text-neutral-500">{context}</span>
            )}
          </p>
          {noVehicles && (
            <p className="mt-1 text-sm text-neutral-400">
              {NO_VEHICLE_CAUSE} <strong className="text-neutral-200">Check again</strong> in Settings. {NO_VEHICLE_MAIN_ACCOUNT}
            </p>
          )}
        </div>
        {!noVehicles && demoEnabled && <SampleTruckCard compact />}
        <Link
          to="/settings?tab=account#rivian"
          className="shrink-0 rounded-md bg-emerald-600 px-4 py-2 text-sm font-semibold text-white transition hover:bg-emerald-500"
        >
          {noVehicles ? "Fix in Settings" : "Connect Rivian"}
        </Link>
      </div>
    </Card>
  );
}

// SampleTruckCard: a way to look around before connecting. Opens the
// public demo (a generated truck, read-only).
function SampleTruckCard({ compact = false }: { compact?: boolean }) {
  return (
    <div className={`rounded-lg border border-neutral-800 bg-neutral-900/40 ${compact ? "p-2" : "p-3"}`}>
      <div className="text-sm font-medium text-neutral-100">Try with a sample truck</div>
      {!compact && (
        <p className="mt-0.5 text-xs text-neutral-400">
          Look around with generated data first. Nothing of yours is used.
        </p>
      )}
      <Link to="/demo" className="mt-1 inline-block text-xs text-emerald-300 hover:underline">
        Open the demo →
      </Link>
    </div>
  );
}
