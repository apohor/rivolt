import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cookieDomain, rememberSignupSource, sourceFor } from "./signupSource";

describe("sourceFor", () => {
  it("prefers utm_source and buckets it", () => {
    expect(sourceFor("?utm_source=Reddit", "https://www.google.com/")).toBe("reddit");
    expect(sourceFor("?utm_source=appstore", "")).toBe("app_store");
    expect(sourceFor("?utm_source=rivianforums", "")).toBe("rivian_forums");
    expect(sourceFor("?utm_source=newsletter-x", "")).toBe("other");
  });
  it("buckets the referrer host, never keeping it", () => {
    expect(sourceFor("", "https://www.google.com/")).toBe("google");
    expect(sourceFor("", "https://www.google.co.uk/")).toBe("google");
    expect(sourceFor("", "https://gemini.google.com/app")).toBe("ai");
    expect(sourceFor("", "https://chatgpt.com/")).toBe("ai");
    expect(sourceFor("", "https://old.reddit.com/r/Rivian/comments/x")).toBe("reddit");
    expect(sourceFor("", "https://www.rivianforums.com/forum/threads/1")).toBe("rivian_forums");
    expect(sourceFor("", "https://discord.com/channels/1/2")).toBe("discord");
    expect(sourceFor("", "https://apps.apple.com/us/app/rivolt/id1")).toBe("app_store");
    expect(sourceFor("", "https://duckduckgo.com/")).toBe("search");
    expect(sourceFor("", "https://t.co/abc")).toBe("social");
    expect(sourceFor("", "https://someblog.example/post")).toBe("other");
  });
  it("is direct with nothing, and says nothing for our own sites and sign-in providers", () => {
    expect(sourceFor("", "")).toBe("direct");
    expect(sourceFor("", "not a url")).toBe("direct");
    expect(sourceFor("", "https://rivolt.dev/settings")).toBeNull();
    expect(sourceFor("", "https://auth.rivolt.dev/")).toBeNull();
    expect(sourceFor("", "https://accounts.google.com/")).toBeNull();
    expect(sourceFor("", "https://appleid.apple.com/")).toBeNull();
    expect(sourceFor("", "https://github.com/")).toBeNull();
  });
});

describe("rememberSignupSource", () => {
  const clear = () => {
    document.cookie = "rivolt_src=; Path=/; Max-Age=0";
  };
  const cookie = () => document.cookie.match(/(?:^|;\s*)rivolt_src=([a-z_]+)/)?.[1];
  beforeEach(clear);
  afterEach(() => {
    clear();
    Object.defineProperty(navigator, "globalPrivacyControl", { value: undefined, configurable: true });
  });

  it("keeps the first real source and only the bucket", () => {
    rememberSignupSource("", "https://www.reddit.com/r/Rivian/comments/abc?x=1");
    expect(cookie()).toBe("reddit");
    expect(document.cookie).not.toContain("comments");
    rememberSignupSource("", "https://www.google.com/");
    expect(cookie()).toBe("reddit");
    rememberSignupSource("", "");
    expect(cookie()).toBe("reddit");
  });
  it("lets a real source replace direct, and our own pages set direct only when nothing is kept", () => {
    rememberSignupSource("", "https://rivolt.dev/");
    expect(cookie()).toBe("direct");
    rememberSignupSource("?utm_source=discord", "");
    expect(cookie()).toBe("discord");
  });
  it("writes nothing under Global Privacy Control", () => {
    Object.defineProperty(navigator, "globalPrivacyControl", { value: true, configurable: true });
    rememberSignupSource("", "https://www.reddit.com/");
    expect(cookie()).toBeUndefined();
  });
});

describe("cookieDomain", () => {
  it("shares the cookie between the public demo and the app only", () => {
    expect(cookieDomain("rivolt.dev")).toBe("; Domain=rivolt.dev");
    expect(cookieDomain("demo.rivolt.dev")).toBe("; Domain=rivolt.dev");
    expect(cookieDomain("preview.rivolt.dev")).toBe("");
    expect(cookieDomain("localhost")).toBe("");
    expect(cookieDomain("evilrivolt.dev")).toBe("");
  });
});
