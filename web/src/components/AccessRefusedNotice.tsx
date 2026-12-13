import { Link } from "react-router-dom";
import type { NowSnapshot } from "../lib/api";

// Rivian's account for this person no longer lets Rivolt read the truck (the server saw both live feeds refused and no frame since).
// Calm and plain: what is happening, what it costs, one thing to check, one thing to try. Never shown for rate limits, outages or
// any other error: the server only sends `access: "refused"` for that one case.
export const REFUSED_NOTICE_TEXT =
  "Rivian isn't giving Rivolt access to this truck right now, so new drives and charges aren't being recorded. " +
  "Check the truck still shows in your Rivian app. If it does, sign out of Rivian in Rivolt Settings and sign back in.";

export function accessRefused(server: Pick<NowSnapshot, "access"> | null | undefined): boolean {
  return server?.access === "refused";
}

export default function AccessRefusedNotice() {
  return (
    <div
      role="status"
      data-testid="access-refused"
      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-950/20 px-3 py-2 text-sm text-amber-200"
    >
      <span className="min-w-0 flex-1 basis-60">{REFUSED_NOTICE_TEXT}</span>
      <Link to="/settings?tab=account" className="shrink-0 font-medium underline underline-offset-2">
        Open Settings
      </Link>
    </div>
  );
}
