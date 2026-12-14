import { useQuery } from "@tanstack/react-query";
import { backend } from "./api";
import { planState } from "./plan";

// Whether the signed-in account is on the free plan (never had Pro, or lapsed), for a card whose data is Pro-only. A free account's request for
// it is answered HTTP 402, which a browser logs as a console error even though the card expects it, so the card asks only once this says it
// is not free, and shows its Pro notice from here. `ready` is false until the account is known; an account whose plan can't be read (the
// request failed) counts as not free, so the card asks and the server decides. Billing off (self-hosted) and the demo are not free.
export function useFreePlan(): { ready: boolean; free: boolean } {
  const me = useQuery({ queryKey: ["auth", "me"], queryFn: () => backend.whoami(), staleTime: 5 * 60_000 });
  const kind = planState(me.data).kind;
  return { ready: !me.isPending, free: kind === "free" || kind === "lapsed" };
}
