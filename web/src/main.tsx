import { retryUnlessLimit } from "./lib/proLimit";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { MutationCache, QueryCache, QueryClient } from "@tanstack/react-query";
import { BrowserRouter } from "react-router-dom";
import App from "./App";
import { AppShell } from "./lib/sideQueryClient";
import { isTermsRequiredError } from "./lib/terms";
import { registerServiceWorker } from "./pwa";
import { rememberSignupSource } from "./lib/signupSource";
// Catches the browser's install prompt early (it fires once, at load); the first-charge card offers it.
import "./lib/installPrompt";
import "./index.css";

// A request the server refused with terms_required means the Terms gate should be showing: refetch who we are.
// Where this visit came from, as one bucket in the first-party rivolt_src cookie, for the account a signup creates (users.signup_source).
rememberSignupSource();

const termsRequired = (e: unknown) => {
  if (isTermsRequiredError(e)) void queryClient.invalidateQueries({ queryKey: ["auth", "me"] });
};
const queryClient: QueryClient = new QueryClient({
  queryCache: new QueryCache({ onError: termsRequired }),
  mutationCache: new MutationCache({ onError: termsRequired }),
  defaultOptions: {
    // A free account's 402 is an answer, never retried; everything else keeps react-query's three tries.
    queries: { staleTime: 30_000, refetchOnWindowFocus: false, retry: retryUnlessLimit(3) },
  },
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter>
      <AppShell appClient={queryClient}>
        <App />
      </AppShell>
    </BrowserRouter>
  </StrictMode>,
);

// Register the PWA service worker after the app mounts. No-op on
// insecure origins, non-service-worker browsers, or during SSR.
registerServiceWorker();
