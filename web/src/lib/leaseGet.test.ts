import { afterEach, describe, expect, it, vi } from "vitest";
import { backend } from "./api";
import { stubFetchRoutes } from "../test/fetchRoutes";

// "No lease" is asked for as ?missing=null, which the server answers 200 null: a 404 is logged in the browser console even when expected.
describe("leaseGet", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("asks for a quiet answer and reads null as no lease", async () => {
    const fetch = stubFetchRoutes({ "/api/vehicles/v1/lease": { body: null } });
    expect(await backend.leaseGet("v1")).toBeNull();
    expect(String(fetch.mock.calls[0][0])).toBe("/api/vehicles/v1/lease?missing=null");
  });

  it("still reads a 404 from an older server as no lease", async () => {
    stubFetchRoutes({});
    expect(await backend.leaseGet("v1")).toBeNull();
  });

  it("returns the terms when there is a lease", async () => {
    stubFetchRoutes({ "/api/vehicles/v1/lease": { body: { term_months: 36 } } });
    expect(await backend.leaseGet("v1")).toEqual({ term_months: 36 });
  });
});
