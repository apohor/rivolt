import { ApiError } from "./api";

// What the user is told when connecting to Rivian fails, by the class the server sends (user_action, transient, outage,
// rate_limited, unknown). The server's own text is never shown as is: for anything but a rejected password it is the upstream
// message, which can read like a Rivolt bug. `track` is the failure class for the event (the server's allowed values).
export type ConnectFailure = {
  cls: "user_action" | "transient" | "outage" | "rate_limited" | "unknown";
  title: string;
  body: string;
  track: "user-action" | "rate" | "mfa" | "other";
};

const classOf = (err: unknown): ConnectFailure["cls"] => {
  const c = err instanceof ApiError && err.body && typeof err.body === "object" ? (err.body as { class?: unknown }).class : undefined;
  return c === "user_action" || c === "transient" || c === "outage" || c === "rate_limited" ? c : "unknown";
};

export function connectFailure(err: unknown, step: "password" | "code"): ConnectFailure {
  const cls = classOf(err);
  // The server refuses a connect from a paused account (402 pro_required): the way on is to subscribe, not to retry.
  if (err instanceof ApiError && err.status === 402) {
    return { cls, title: "Subscribe to connect", body: "Recording is paused until you subscribe to Rivolt Pro. Your history is kept, and recording resumes when you subscribe.", track: "other" };
  }
  if (cls === "rate_limited") {
    return {
      cls,
      title: "Too many tries right now",
      body: "Sign-in is paused for a few minutes. Wait about 10 minutes, then try once more; your details are fine as long as they match the Rivian app.",
      track: "rate",
    };
  }
  // Rivian answers an expired or superseded code with a server error, which the server classes as an outage. On the code step the same
  // code would fail again, so the way on is a new code; we cannot tell the two causes apart and do not say which it was.
  if (step === "code" && cls === "outage") {
    return {
      cls,
      title: "That code may have expired",
      body: "The code may have expired, or Rivian didn't answer. Start again to get a new code.",
      track: "mfa",
    };
  }
  if (cls === "transient" || cls === "outage") {
    return {
      cls,
      title: "Rivian isn't answering right now",
      body: "This isn't a problem with your details. Rivian's sign-in is slow or down; try again in a few minutes.",
      track: "other",
    };
  }
  if (step === "code") {
    return { cls, title: "That code didn't work", body: "Codes expire after a few minutes. Enter the newest code you received, or start the sign-in again to get a new one.", track: "mfa" };
  }
  if (cls === "user_action") {
    return {
      cls,
      title: "Rivian didn't accept that sign-in",
      body: "Check the email and password; they're the ones you use in the Rivian app. If this is a driver account, the driver has to accept your invite and set their own password in the Rivian app first.",
      track: "user-action",
    };
  }
  return { cls, title: "Couldn't sign in", body: "Something went wrong on the way to Rivian. Try again in a few minutes.", track: "other" };
}
