# Rivolt on the App Store: listing text

The text App Store Connect asks for, kept here so a change is one reviewed PR (growth writes it, DA checks it, the owner pastes it into App Store Connect; **nothing here is submitted by CI**). `check_listing.py` runs in the iOS workflow and fails when a field is over Apple's limit, when the review notes mention a password or hold an email address (this repo is public: demo or review account details go only in App Store Connect's private field), or when a screenshot caption uses a banned word.

Each `##` heading below is one field; its text runs to the next heading.

## Name
Rivolt: EV charge & drive log

## Name fallback
Rivolt

## Subtitle
Rivian charge costs & range

## Promotional text
Free tier and Pro tier. See your Rivian's drives, each charge's cost and its source, tire pressures and parked drain. Open source. Unofficial.

## Description
Rivolt is an open-source companion for Rivian owners. It records your truck's drives and charges, prices each charge, using what Rivian billed where it billed, otherwise your rate or a labelled estimate, and shows where each figure came from.

ON YOUR IPHONE
• Now: charge level, range, what the truck is doing and how fresh that reading is, with a switcher if you have more than one truck.
• Activity and Money: every drive with its route and charts, every charge with kWh, cost and the source of the price, and a monthly statement.
• Truck: tire pressures with a plain "Low" below 32 psi or when the truck says so, and parked drain.

HOW IT WORKS
Sign in with your Rivolt account through a browser sheet. The app never sees your Rivian password. It keeps only a Rivolt sign-in token, which you can revoke from Signed-in devices. We recommend connecting a second Rivian account added as an Authorized Driver, so you can remove Rivolt from the Rivian app at any time. Rivolt sends no commands to your truck (no locks, climate or charging controls). Reading its data can occasionally wake it.

FREE AND PRO
Rivolt has a free tier and a Pro tier. The free tier records every drive and charge and always includes the full export of your data. Rivolt Pro adds unlimited history and trends, the trip planner with multi-day plans and overnights, plan-vs-actual, every vehicle. Pro belongs to your Rivolt account: sign in to the app with an account that has Pro and it applies. The app also offers Pro as an in-app subscription. If a Pro subscription ends, nothing is deleted and your export stays free.

Estimates are labelled as estimates. Nothing compares your truck with other owners'. There are no ads and no third-party analytics; you can export or delete your data from Settings. The code is open source (MIT) and you can run your own server.

Rivolt is an independent project. It is not affiliated with, endorsed by or sponsored by Rivian. It uses Rivian's unofficial API, so it can break when Rivian changes things.

Terms: https://rivolt.dev/terms · Privacy: https://rivolt.dev/privacy

## Keywords
electric truck,trip planner,tracker,stats,mileage,charger,road trip,battery,efficiency,tire,charging

## Support URL
https://rivolt.dev/support

## Marketing URL
https://rivolt.dev

## Privacy Policy URL
https://rivolt.dev/privacy

## What's New
Trip planner: place search shows a city you type first, the Plan trip button stays above the tab bar on smaller phones, and map labels stay clear of the panels and the screen edge. Subscribe to Rivolt Pro in the app. Share appears only on trips a receipt can be made for. If you like Rivolt, a rating in the App Store helps other Rivian owners find it.

## Review notes
Rivolt is an unofficial companion for Rivian vehicle owners. Tap "Try the demo truck" on the sign-in screen; no account needed (a sample truck with generated data), and it shows Now, Activity, Money, sample trip plans (multi-day plans with overnights are a Pro-tier feature) and Truck. Widgets, push notifications and the charging Live Activity need a real account and a truck, so they are not in the demo. The app sends no commands to vehicles. Sign-in for real owners opens a browser sheet to rivolt.dev.

Pricing: Rivolt has a free tier and a Pro tier. Pro is an auto-renewing subscription (monthly or yearly) bought in the app with in-app purchase, and it can also be bought on the web; either way the app applies it to the signed-in Rivolt account. Account deletion starts in Settings and finishes on rivolt.dev, where the person confirms. We are available in the United States storefront only, matching our Terms (adults in the United States).

The demo truck needs no account: tap "Try the demo truck" on the sign-in screen. To buy Pro, sign in with the review account given in App Review Information (it has no Rivian, so the app shows "Connect your Rivian"). On that screen tap "Rivolt Pro" (the same sheet is in Settings, the person icon at the top right, then Rivolt Pro): it shows the monthly and yearly price, renewal terms, Subscribe, Restore purchases, and Terms and Privacy links. Purchases use the sandbox environment. To try the account flows instead, tap "Sign in", then "Create an account" on the page that opens in the browser sheet; the account can be deleted in the app under Settings, Data, Delete account, which opens the page where the deletion is confirmed.

## Screenshot captions
Six shots at 6.9" and one smaller Dynamic Island size (6.3"), dark primary, one light Now variant if a slot is free; the caption sits at the top, with a small footer "Sample truck, generated data". Demo only: generated data, no real accounts, no Rivian logo, colours or vehicle photos.
1. Your Rivian at a glance
2. What charging actually cost
3. Every drive, route and charts
4. Every charge, with its cost
5. Parked drain, from your truck
6. Sends no commands to your truck. Your Rivian password is never stored.

## Other settings
Age rating 4+. Category Utilities, secondary Travel. "Rivian", "R1T", "R1S" and "R2" appear only descriptively. The name is "Rivolt: EV charge & drive log" (owner, Dec 3: "reconsider app name if it helps with appstore positioning"; this replaces the Nov 28 ruling that the name is "Rivolt" alone). "Rivian" is never in the name or the keywords (guideline 2.3.7); it appears only descriptively: the subtitle (first word), the promotional text ("your Rivian's"), the description and the review notes. Keywords skip words already in the name or subtitle (rivolt, ev, charge, drive, log, costs, range, rivian), since Apple combines words across the fields. If review objects to the name, use "Rivolt" alone (the name fallback). The subtitle starts with "Rivian" (Dec 4, rank research: every small app that ranks for "rivian" has the word in its name or as the first word of its subtitle; RVN Check is #3 with 1 rating on "Rivian delivery checklist"); "Costs & range for Rivian" had it last and did not rank. If review objects to the subtitle, use "Drives & charging for Rivian"; if it objects to "Rivian" at all, use "Costs, range and charging". Next lever if the first five are still out of reach after this version: "for Rivian" in the name (guideline 4.1(c) risk, five live apps do it; needs the owner's call because it reverses the name ruling). Name, subtitle and keywords are version-bound: they go live only with the next app version. The privacy nutrition label is in the readiness notes the lead keeps with the owner's App Store Connect checklist; the app sells Pro as an in-app subscription, so the label has a **Purchases** row (purchase history, linked to the user, used for app functionality, not for tracking), matching `PrivacyInfo.xcprivacy` and the "If you buy Rivolt Pro" section of the privacy policy. This listing describes the product as it is: a free tier and a Pro tier, with Pro bought in the app or on the web. If in-app purchase is ever turned off, the Pro paragraph, What's New, the review notes and the label change in the same PR.
