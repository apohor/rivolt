import { useQuery } from "@tanstack/react-query";
import { backend } from "../lib/api";
import { usePreferences } from "../lib/preferences";
import { useFreePlan } from "../lib/useFreePlan";

// The user's own range estimate near this temperature. Pro-only: a free account is answered 402, which a browser logs as a console error, so it asks once the plan is known and not free.
export function useColdRange(vehicleID: string, tempC: number | null | undefined) {
  const { distanceUnit } = usePreferences();
  const plan = useFreePlan();
  const units = distanceUnit === "km" ? "metric" : "imperial";
  const rounded = tempC == null ? 0 : Math.round(tempC);
  const q = useQuery({
    queryKey: ["cold-range", "now", vehicleID, units, rounded],
    queryFn: () => backend.coldRange(vehicleID, rounded, [], units),
    enabled: tempC != null && plan.ready && !plan.free,
    staleTime: 30 * 60_000,
    retry: 0,
  });
  return q.data ?? null;
}
