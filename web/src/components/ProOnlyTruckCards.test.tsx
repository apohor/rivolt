import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { TrendsCard } from "./TrendsCard";
import { ColdRangeCard } from "./ColdRangeCard";
import { BatteryCapacityCard } from "./BatteryCapacityCard";
import { TruckSummary } from "./TruckSummary";
import { useColdRange } from "./AmbientTempLine";
import { stubFetchRoutes } from "../test/fetchRoutes";
import required from "../../../ios/RivoltTests/Fixtures/err_pro_required.json";

// The Truck tab's Pro cards. A browser logs every HTTP 402 as a console error, so a free account's page must not ask for what the server
// refuses; the card shows its Pro notice from the plan in /api/auth/me instead.

const free = { authenticated: true, user_id: "u1", billing_enabled: true, plan: "free", plan_source: "none" };
const pro = { authenticated: true, user_id: "u1", billing_enabled: true, plan: "pro", plan_source: "stripe" };

function NowColdRange() {
  useColdRange("v1", 12.4);
  return null;
}

function renderCards() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <TruckSummary vehicleID="v1" />
        <BatteryCapacityCard vehicleID="v1" />
        <TrendsCard vehicleID="v1" />
        <ColdRangeCard vehicleID="v1" />
        <NowColdRange />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const proPaths = (fetch: ReturnType<typeof stubFetchRoutes>) =>
  fetch.mock.calls.map((c) => String(c[0]).split("?")[0]).filter((u) => /\/(trends|pack-health|cold-range)$/.test(u));

describe("Truck tab Pro cards", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("a free account sees three Pro notices and the page asks for none of the Pro data", async () => {
    const fetch = stubFetchRoutes({
      "/api/auth/me": { body: free },
      "/api/vehicles/v1/trends": { status: 402, body: required },
      "/api/vehicles/v1/pack-health": { status: 402, body: required },
      "/api/vehicles/v1/cold-range": { status: 402, body: required },
    });
    renderCards();
    await waitFor(() => expect(document.querySelectorAll("[data-pro-limit]")).toHaveLength(3));
    expect(proPaths(fetch)).toEqual([]);
  });

  it("a Pro account still asks for all three", async () => {
    const fetch = stubFetchRoutes({ "/api/auth/me": { body: pro } });
    renderCards();
    await waitFor(() => expect(new Set(proPaths(fetch).map((u) => u.split("/").pop()))).toEqual(new Set(["trends", "pack-health", "cold-range"])));
    expect(document.querySelectorAll("[data-pro-limit]")).toHaveLength(0);
  });
});
