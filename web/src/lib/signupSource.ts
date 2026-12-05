// Where a visitor came from, kept as one small bucket in a first-party cookie (rivolt_src) so the account they create later records it
// (users.signup_source, internal/signupsource). Only the bucket name is stored: never the referrer URL, its path or any query parameter.
// Nothing is written under Do Not Track / Global Privacy Control. The vocabulary must match internal/signupsource Sources (its vocab_test
// checks); the server stores anything else as "unknown".

export const SIGNUP_SOURCES = [
  "app_store",
  "google",
  "search",
  "ai",
  "reddit",
  "rivian_forums",
  "discord",
  "social",
  "github",
  "direct",
  "other",
] as const;
export type SignupSource = (typeof SIGNUP_SOURCES)[number];

const COOKIE = "rivolt_src";
const MAX_AGE_S = 90 * 24 * 3600;

// Hosts that say nothing about how someone found Rivolt: our own sites (rivolt.dev, auth.rivolt.dev, ...) and the sign-in providers a
// visitor comes back from (their redirect makes them the referrer). github.com is one of those (GitHub sign-in), so a visit from the
// public repo is "direct" unless its link carries utm_source=github.
const IGNORED = [/(^|\.)rivolt\.dev$/, /^accounts\.google\.[a-z.]+$/, /^appleid\.apple\.com$/, /^github\.com$/];

const HOSTS: [RegExp, SignupSource][] = [
  [/^(apps|itunes)\.apple\.com$/, "app_store"],
  [/^(gemini\.google\.com|chatgpt\.com|chat\.openai\.com|perplexity\.ai|claude\.ai|copilot\.microsoft\.com)$/, "ai"],
  [/(^|\.)google\.[a-z.]+$/, "google"],
  [/(^|\.)(bing\.com|duckduckgo\.com|search\.yahoo\.com|ecosia\.org|search\.brave\.com|kagi\.com)$/, "search"],
  [/(^|\.)(reddit\.com|redd\.it)$/, "reddit"],
  [/(^|\.)(rivianforums\.com|rivianownersforum\.com|riviantrackr\.com)$/, "rivian_forums"],
  [/(^|\.)(discord\.com|discord\.gg|discordapp\.com)$/, "discord"],
  [
    /(^|\.)(facebook\.com|instagram\.com|t\.co|x\.com|twitter\.com|youtube\.com|youtu\.be|threads\.net|bsky\.app|linkedin\.com|lnkd\.in|tiktok\.com)$/,
    "social",
  ],
];

const UTM: [RegExp, SignupSource][] = [
  [/app_?store|apple/, "app_store"],
  [/chatgpt|openai|perplexity|claude|gemini|copilot/, "ai"],
  [/google/, "google"],
  [/bing|duckduckgo|yahoo|ecosia|brave|kagi/, "search"],
  [/reddit/, "reddit"],
  [/forum/, "rivian_forums"],
  [/discord/, "discord"],
  [/facebook|instagram|twitter|^x$|^t\.co$|youtube|threads|bluesky|bsky|linkedin|tiktok|mastodon/, "social"],
  [/github/, "github"],
];

// sourceFor is the bucket for one page load: from utm_source first, then the referrer's host; "direct" with neither; null when the
// referrer is one of ours or a sign-in provider (no information, keep what we have).
export function sourceFor(search: string, referrer: string): SignupSource | null {
  const utm = new URLSearchParams(search).get("utm_source")?.trim().toLowerCase();
  if (utm) {
    for (const [re, b] of UTM) if (re.test(utm)) return b;
    return "other";
  }
  if (!referrer) return "direct";
  let host: string;
  try {
    host = new URL(referrer).hostname.toLowerCase().replace(/^www\./, "");
  } catch {
    return "direct";
  }
  if (!host) return "direct";
  if (IGNORED.some((re) => re.test(host))) return null;
  for (const [re, b] of HOSTS) if (re.test(host)) return b;
  return "other";
}

// cookieDomain shares the cookie between the public demo (demo.rivolt.dev) and the app (rivolt.dev): the demo's sign-up button sends
// visitors to rivolt.dev, whose referrer is then ours and says nothing, so the source the demo saw must already be in the cookie.
// Anywhere else (preview, localhost) the cookie stays on its own host.
export function cookieDomain(hostname: string): string {
  return hostname === "rivolt.dev" || hostname === "demo.rivolt.dev" ? "; Domain=rivolt.dev" : "";
}

function dntOn(): boolean {
  const n = typeof navigator !== "undefined" ? (navigator as Navigator & { globalPrivacyControl?: boolean }) : null;
  return !!n && (n.doNotTrack === "1" || n.globalPrivacyControl === true);
}

function readCookie(): string | null {
  const m = document.cookie.match(/(?:^|;\s*)rivolt_src=([a-z_]+)/);
  return m ? m[1] : null;
}

// rememberSignupSource runs once per page load. The first real source wins: a later visit only replaces "direct" (or nothing), so a
// bookmark visit after a Reddit link keeps "reddit".
export function rememberSignupSource(search = window.location.search, referrer = document.referrer): void {
  try {
    if (dntOn()) return;
    const existing = readCookie();
    const next = sourceFor(search, referrer) ?? (existing ? null : "direct");
    if (!next) return;
    if (existing && existing !== "direct" && (SIGNUP_SOURCES as readonly string[]).includes(existing)) return;
    if (existing === next) return;
    const secure = window.location.protocol === "https:" ? "; Secure" : "";
    document.cookie = `${COOKIE}=${next}; Path=/; Max-Age=${MAX_AGE_S}; SameSite=Lax${secure}${cookieDomain(window.location.hostname)}`;
  } catch {
    /* never affects the app */
  }
}
