# App Privacy answers for App Store Connect (iPhone 1.5.16)

What the owner enters under App Store Connect > the app > App Privacy. Nothing here is submitted by CI. Sources: `web/src/content/privacy.md` (Last updated December 5, 2026, "If you buy Rivolt Pro"), `ios/Rivolt/PrivacyInfo.xcprivacy` (the app's manifest), the widget and notification-service manifests (collect nothing), and the pinned MapLibre package's own manifest (collects nothing). Not seen: App Store Connect's current form; its screens may be worded a little differently.

## Step 1: "Do you or your third-party partners collect data from this app?"

**Yes.**

## Step 2: data types (tick these nine, nothing else)

For every row except Product Interaction: **Linked to the user: Yes. Used for tracking: No. Purpose: App Functionality only** (do not tick Analytics, Product Personalization, Developer's Advertising, Third-Party Advertising or Other Purposes). For Product Interaction: **Linked: Yes. Tracking: No. Purpose: Analytics only.**

| App Store Connect category | Data type | Purpose | What it is in Rivolt |
|---|---|---|---|
| Contact Info | Email Address | App Functionality | the account's email |
| Contact Info | Name | App Functionality | the display name |
| Identifiers | User ID | App Functionality | the account id |
| Identifiers | Device ID | App Functionality | the push address (and the sign-in token's device record) |
| Location | Precise Location | App Functionality | where the truck drove, charged and is parked (from the truck, not the phone) |
| Financial Info | Other Financial Info | App Functionality | the cost of each charge |
| Other Data | Other Data Types | App Functionality | vehicle id, battery, tire and other truck readings |
| Usage Data | Product Interaction | Analytics | the app or web client and sign-up source an account was created from, and which client it was last seen on (recorded since web v1.5.15); used to count active users per client |
| Purchases | Purchase History | App Functionality | Apple's record of a Pro purchase (transaction id, product, dates, renewal state), kept with the account to apply Pro |

Everything else is **not collected**: no Health, Browsing History, Search History, Contacts, Photos or Videos, Audio, Diagnostics (no crash or performance data leaves the app), Payment Info (Apple takes the payment; Rivolt never sees a card, billing address or bank details), Sensitive Info, User Content, or Coarse Location from the phone.

## Step 3: tracking

"Do you or your third-party partners use data for tracking?" **No.** The app has no advertising or analytics SDK and does not ask for tracking permission; the manifest says tracking false.

## Why each gap in the policy is not an extra row

- 90-day technical logs (IP address, account id, vehicle id): Apple's list has no IP-address row; the account id is User ID and the vehicle id is Other Data, both already ticked. The policy carries the 90 days.
- Product analytics: the sign-up client and source, and the client an account was last seen on, are recorded with the account and counted per client (Product Interaction, Analytics). User ID stays App Functionality only: the account id is not shared with any analytics service, and the counts are made in Rivolt's own database. The iPhone app has no analytics SDK and no other analytics events.
- Optional AI drive analysis (the owner turns it on): covered by Precise Location and Other Data, purpose App Functionality; no advertising.
- Sign in with Google, GitHub or Apple: covered by Email Address, Name and User ID.
- Push: Device ID, already ticked.
- Pro purchase: Purchase History is its own row (above). The random account id given to Apple with a purchase is the User ID already ticked.

## Step 4: the privacy policy URL

`https://rivolt.dev/privacy`. If its text changes before submission, bump its "Last updated" date in the same change.

## Check before pressing Publish

- The label shows nine data types, all "Linked to You", none "Used to Track You".
- Nothing about sign-in on the website changed the app's manifest: if `PrivacyInfo.xcprivacy` gains a data type, this sheet and the label change together.
