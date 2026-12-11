import type { ReactNode } from "react";
import { inDemo } from "../lib/demo";

// The public demo's "Pro" marks: one small filled pill ("Pro", the accent as fill and the page background as text, the same as in the App Store
// screenshots and the iPhone demo's tag; colours in index.css) on every feature that is part of Rivolt Pro, so a visitor sees what is free and
// what is Pro. Demo only: it renders nothing in the signed-in app, whatever the plan. It is a mark, not a button: no price, no buy or upgrade
// link, no sheet.
export function ProTag({ className = "" }: { className?: string }) {
  if (!inDemo()) return null;
  return (
    <span data-pro-tag className={`inline-flex shrink-0 items-center whitespace-nowrap rounded-full px-2 py-px align-middle text-[11px] font-semibold leading-4 ${className}`}>
      Pro
    </span>
  );
}

// "Part of Pro": the short line under a Pro feature that opens (demo only), with the tag. Facts only.
export function ProNote({ children = "Part of Pro", className = "" }: { children?: ReactNode; className?: string }) {
  if (!inDemo()) return null;
  return (
    <p data-pro-note className={`flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-neutral-400 ${className}`}>
      <ProTag />
      <span>{children}</span>
    </p>
  );
}
