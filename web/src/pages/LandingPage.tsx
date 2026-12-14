import { Link } from "react-router-dom";
import { useEffect, useState } from "react";
import Logo from "../components/Logo";
import { getConfig } from "../lib/config";
import { track } from "../lib/track";
import HeroTrip from "./landing/HeroTrip";
import Terrain from "./landing/Terrain";
import PhoneTour from "./landing/PhoneTour";
import PlannerShots from "./landing/PlannerShots";
import { visitSourceProps } from "../lib/visitSource";
import appStoreBadge from "../assets/landing/app-store-badge.svg";
import "../styles/landing.css";

// Public main page for signed-out visitors, rendered at "/" only when the
// install enables it (#1909). One job: open the trip planner demo or connect
// a truck. Every figure on it is the demo truck's and is labelled as a
// sample; the planner screenshots are real (radar layer on). No prices, no
// trial or "free" wording, nothing from another host. Title, description,
// canonical and structured data come from the server (internal/api/seo.go).

const REPO = "https://github.com/apohor/rivolt";
// The public sample-truck demo lives on its own host. On the hosted
// instance the page links there; a self-host has no such host and shows
// its in-app /demo only when its operator enabled it.
// The iPhone app's App Store page (US storefront). The badge is Apple's
// unmodified black "Download on the App Store" artwork (Apple Marketing
// Resources), shown at 48 px high with the clear space Apple asks for.
const APP_STORE_URL = "https://apps.apple.com/us/app/rivolt/id6825161352";
const DEMO_URL = "https://demo.rivolt.dev";
// The hero's sample trip (Las Vegas weekend, internal/demo/trips): the CTA
// opens that same plan, cost included, in the demo planner.
const SAMPLE_TRIP = "/demo/trips/plan?preset=7041ba4f-947f-50d3-882d-e5f5f9d08b82";

// The first pricing card: what a new visitor gets without paying. There is no free recording tier for new accounts.
const TRIAL_CARD =
  "The demo is free: a sample truck with generated data, no account and no Rivian sign-in. Add your own truck and Rivolt Pro is yours for 30 days, with no card; the 30 days start when you connect it. Then a 7-day grace period, and recording pauses until you subscribe. Nothing is deleted, and exporting everything Rivolt holds and deleting your account are free, always."

function Arrow() {
  return (
    <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 8h10M9 4l4 4-4 4" />
    </svg>
  );
}

// A link into the demo: in-app on an install with the demo on, else the
// public demo host. demo_click carries only where it sits (hero or footer).
function DemoLink({ path, where, className, children }: { path: string; where: "hero" | "footer"; className?: string; children: React.ReactNode }) {
  const { demoEnabled } = getConfig().features;
  const onClick = () => track("demo_click", { where });
  return demoEnabled ? (
    <Link to={path} onClick={onClick} className={className}>
      {children}
    </Link>
  ) : (
    <a href={`${DEMO_URL}${path}`} onClick={onClick} className={className}>
      {children}
    </a>
  );
}

function Tile({ icon, title, children }: { icon: React.ReactNode; title: React.ReactNode; children: React.ReactNode }) {
  return (
    <article className="lp-tile rv">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        {icon}
      </svg>
      <div>
        <h3>{title}</h3>
        <p>{children}</p>
      </div>
    </article>
  );
}

function Claim({ title, body, children }: { title: React.ReactNode; body: string; children?: React.ReactNode }) {
  return (
    <article className="lp-tile rv">
      <div>
        <h3>{title}</h3>
        <p>{body}</p>
        {children}
      </div>
    </article>
  );
}

export default function LandingPage() {
  const { features, designPreview } = getConfig();
  const { demoEnabled, signupEnabled } = features;
  // Design key signup_v2 (preview): the two doors "Add my truck" / "Try a sample truck", "free tier and Pro tier". Off, the page is unchanged.
  const v2 = !!designPreview?.includes("signup_v2");
  const hosted = /(^|\.)rivolt\.dev$/.test(window.location.hostname);
  const demo = demoEnabled || hosted;
  const connect = signupEnabled ? { to: "/signup", label: "Connect your Rivian" } : { to: "/login", label: "Sign in" };
  const [stuck, setStuck] = useState(false);
  useEffect(() => {
    // Referrer host and utm_source only (tokens, never a full URL).
    track("landing_view", visitSourceProps(window.location.search, document.referrer));
  }, []);
  useEffect(() => {
    const onScroll = () => setStuck(scrollY > 8);
    addEventListener("scroll", onScroll, { passive: true });
    return () => removeEventListener("scroll", onScroll);
  }, []);

  const ctas = (where: "hero" | "footer") =>
    v2 ? (
      <div className="cta">
        <Link to={connect.to} className="btn go">
          {signupEnabled ? "Add my truck" : connect.label}
          <Arrow />
        </Link>
        {demo && (
          <DemoLink path="/demo" where={where} className="btn">
            Try a sample truck
          </DemoLink>
        )}
      </div>
    ) : (
    <div className="cta">
      {demo && (
        <DemoLink path={SAMPLE_TRIP} where={where} className="btn go">
          Plan a sample trip
          <Arrow />
        </DemoLink>
      )}
      <Link to={connect.to} className={demo ? "btn" : "btn go"}>
        {connect.label}
      </Link>
    </div>
    );

  return (
    <div className="lp">
      <header className="lp-nav" data-stuck={String(stuck)}>
        <div className="wrap">
          <span className="lp-logo">
            <Logo size={24} />
            Rivolt
          </span>
          <nav aria-label="Sections">
            <a href="#planner">Trip planner</a>
            <a href="#tour">Your truck</a>
          </nav>
          <Link to="/login" className="signin">
            Sign in
          </Link>
          {demo && (
            <DemoLink path="/demo" where="hero" className="btn go sm">
              {v2 ? "Try a sample truck" : "Try the demo"}
            </DemoLink>
          )}
        </div>
      </header>

      <main>
        <div className="lp-hero">
          <Terrain />
          <div className="wrap lp-hero-grid">
            <div>
              <p className="tag">
                <b>Trip planner for Rivian owners</b>
              </p>
              <h1>
                <span className="w">Plan</span> <span className="w" style={{ animationDelay: ".07s" }}>the</span>{" "}
                <span className="w" style={{ animationDelay: ".14s" }}>trip.</span>{" "}
                <br />
                <span className="w" style={{ animationDelay: ".25s" }}>
                  <em>Charging</em>
                </span>{" "}
                <span className="w" style={{ animationDelay: ".33s" }}>
                  <em>included.</em>
                </span>
              </h1>
              <p className="lede">
                Where to stop, how long to charge, what you arrive with and what it costs. And how weather and elevation will affect your trip.
                {v2 && " Every drive and charge of your own truck, recorded for you."}
              </p>
              {ctas("hero")}
              {v2 ? (
                <>
                  <p className="fine">
                    Add my truck: create an account, then sign in to Rivian. About two minutes; your truck shows up right away.
                    {demo && " Try a sample truck: generated data, no account, no Rivian sign-in."}
                  </p>
                  <p className="fine">
                    Rivolt is not affiliated with Rivian. <Link to="/safe-to-connect">Is it safe to connect?</Link>
                  </p>
                </>
              ) : (
                demo && <p className="fine">The demo uses a sample truck and needs no account.</p>
              )}
            </div>
            <HeroTrip />
            <p className="fine">
              {v2 ? (
                <>30 days of Pro on your truck, no card; then Rivolt Pro is $3.99 a month or $34.99 a year. The demo is free. Sign up with Apple, Google, GitHub or your email.</>
              ) : (
                <>
                  {demo ? "The demo uses a generated sample truck: no sign-in, no Rivian account. " : ""}
                  30 days of Pro on your truck, no card; then Rivolt Pro is $3.99 a month or $34.99 a year. The demo is free. Sign up with Apple, Google or GitHub; no invite needed while there is room.
                </>
              )}
            </p>
          </div>
        </div>

        <section className="lp-planner" id="planner" aria-labelledby="lp-planner-h">
          <div className="wrap">
            <div className="head rv">
              <p className="tag">
                <b>Trip planner</b>
              </p>
              <h2 id="lp-planner-h">
                The route, the stops, the <em className="amber">bill.</em>
              </h2>
            </div>
            <PlannerShots />
            {/* The shots show our map, so they carry its credits (the words of the map's own attribution, BASEMAP_ATTRIBUTION) and the radar's source. */}
            <p className="lp-shot-credit">
              Map:{" "}
              <a href="https://protomaps.com" target="_blank" rel="noopener">
                Protomaps
              </a>{" "}
              ©{" "}
              <a href="https://openstreetmap.org/copyright" target="_blank" rel="noopener">
                OpenStreetMap
              </a>{" "}
              contributors · Radar: NOAA/NWS
            </p>
            <div className="lp-bento">
              <Tile title="Stops chosen for you" icon={<path d="M13 3 5 13h6l-1 8 8-10h-6z" />}>
                Charger, minutes plugged in and the charge you arrive with.
              </Tile>
              <Tile title="Weather and elevation" icon={<path d="M7 17a4.5 4.5 0 0 1 .6-8.96A6 6 0 0 1 19 9.5 3.8 3.8 0 0 1 18 17zM9 20v1M13 20v1M17 20v1" />}>
                See how weather and climbs will affect your trip, with a live radar layer on the map.
              </Tile>
              <Tile title="What is on the way" icon={<path d="M3 20h18M5 20V9l7-5 7 5v11M10 20v-5h4v5" />}>
                Chargers, hotels and campgrounds, plus your own stops.
              </Tile>
              <Tile title="Multi-day trips" icon={<path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5z" />}>
                Overnight stays, and plan vs actual when you are back.
              </Tile>
            </div>
          </div>
        </section>

        <section id="tour" aria-labelledby="lp-tour-h">
          <div className="wrap">
            <div className="head rv">
              <p className="tag">
                <b>Between trips</b>
              </p>
              <h2 id="lp-tour-h">
                And every mile <em>in between.</em>
              </h2>
            </div>
            <PhoneTour />
          </div>
        </section>

        <section id="pricing" aria-labelledby="pricing-heading">
          <div className="wrap">
          <div className="head rv">
            <p className="tag">
              <b>Pricing</b>
            </p>
            <h2 id="pricing-heading">
              {v2 ? (
                <>
                  Demo, trial and <em>Pro tier</em>
                </>
              ) : (
                <>
                  Demo, trial and <em>Pro</em>
                </>
              )}
            </h2>
          </div>
          <div className="grid gap-6 md:grid-cols-2">
            <Claim
              title="Demo and 30-day trial"
              body={TRIAL_CARD}
            />
            <Claim
              title={v2 ? "Pro tier: $3.99 a month or $34.99 a year" : "Rivolt Pro: $3.99 a month or $34.99 a year"}
              body="Every drive and charge of your truck recorded, unlimited history and trends, range near a temperature, the trip planner (accounts that signed up before it became Pro keep a single-day plan and three saved trips), multi-day plans with hotel and campground overnights, re-plan from where the truck is, plan-vs-actual, unlimited saved trips, every vehicle, and every iPhone widget except the small Now widget. Stop paying and nothing is deleted."
            >
              <Link to="/support" className="mt-3 inline-block text-sm text-emerald-300 hover:underline">
                What is free, what Pro costs, what happens if you stop
              </Link>
            </Claim>
          </div>
          <p className="fine">
            Subscribe on the web or in the iPhone app. Web payments through Stripe; Rivolt never sees your card. Web purchases need a US billing address for now. Self-hosting is complete and free. Not affiliated with Rivian.
          </p>
          </div>
        </section>

        <section style={{ paddingTop: 0 }} aria-labelledby="lp-next-h">
          <div className="wrap">
            <div className="head rv">
              <p className="tag">
                <b>New</b>
              </p>
              <h2 id="lp-next-h">
                The <em>iPhone</em> app is here.
              </h2>
            </div>
            <div className="lp-bento" style={{ maxWidth: 860 }}>
              <article className="lp-tile rv">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <rect x="7" y="2.5" width="10" height="19" rx="2.5" />
                  <path d="M11 18.5h2" />
                </svg>
                <div>
                  <h3>iPhone app</h3>
                  <p>Your truck, drives and charges in your pocket: widgets, the charging Live Activity and push alerts.</p>
                  <a className="lp-appstore" href={APP_STORE_URL} rel="noopener">
                    <img src={appStoreBadge} alt="Download on the App Store" height={48} />
                  </a>
                </div>
              </article>
            </div>
          </div>
        </section>

        <section style={{ paddingTop: 0 }} aria-labelledby="lp-close-h">
          <div className="wrap">
            <div className="lp-close-box rv">
              <svg className="road" viewBox="0 0 520 300" fill="none" aria-hidden="true">
                <path
                  d="M92 238 C134 244 164 244 172 228 S190 178 204 159 S256 140 274 130 S312 104 328 98 S372 92 382 80 S404 36 410 18"
                  stroke="#5ee9b5"
                  strokeWidth="5"
                  strokeLinecap="round"
                  pathLength={1}
                />
              </svg>
              <h2 id="lp-close-h">
                Where to <em>next?</em>
              </h2>
              {ctas("footer")}
            </div>
          </div>
        </section>
      </main>

      <footer className="lp-footer">
        <div className="wrap">
          <nav aria-label="More from Rivolt">
            <a href={REPO}>GitHub</a>
            <Link to="/privacy">Privacy</Link>
            <Link to="/terms">Terms</Link>
            <Link to="/support">Support</Link>
            <Link to="/safe-to-connect">Is it safe to connect?</Link>
            <Link to="/moving-from-electrafi">Moving from ElectraFi</Link>
            <Link to="/lease-calculator">Lease calculator</Link>
            {demo && (
              <DemoLink path="/demo" where="footer">
                {v2 ? "Sample truck" : "Demo"}
              </DemoLink>
            )}
          </nav>
          <p>
            Rivian is a trademark of Rivian Automotive, LLC. Rivolt is an independent, open-source project and is not affiliated with, endorsed by
            or sponsored by Rivian.
          </p>
          <p>
            Apple and the Apple logo are trademarks of Apple Inc., registered in the U.S. and other countries. App Store is a service mark of Apple
            Inc., registered in the U.S. and other countries.
          </p>
          {hosted && <p>Operated by ZeroDowntime LLC · support@rivolt.dev</p>}
        </div>
      </footer>
    </div>
  );
}
