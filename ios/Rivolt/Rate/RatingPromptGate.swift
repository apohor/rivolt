import Foundation

/// When the app may ask the system for an App Store rating (SwiftUI `requestReview` / `SKStoreReviewController`).
///
/// Apple owns the dialog and throttles it (about three prompts per 365 days, and it may show nothing), so this is only a
/// request made at a genuine positive moment; nothing here assumes the dialog appeared, and there is no custom "rate us?"
/// gate in front of it (App Store guideline 1.1.7). The call site asks only after the person has looked at their own real
/// recorded drives and charges — never on launch, never after a failure, never for the demo truck or an account with no
/// truck or no data.
///
/// On top of Apple's cap we self-limit: at most once per app version, and not before the app has been opened on
/// `minDistinctOpenDays` separate days (so never right after install). The predicate is pure so every case is testable.
enum RatingPromptGate {
    /// At least this many separate calendar days the app was opened (signed in) before the first prompt. Keeps us well
    /// under Apple's cap and well past install.
    static let minDistinctOpenDays = 3

    struct Inputs: Equatable {
        /// The demo truck is open (sample account, no sign-in): never prompt.
        var isDemo: Bool
        /// A real account is signed in (not signed out).
        var isSignedIn: Bool
        /// The account has at least one truck.
        var hasVehicle: Bool
        /// The loaded Activity feed holds at least one real recorded drive or charge.
        var hasRecordedActivity: Bool
        /// The person just hit a failure or a re-auth (sign-in needed, terms, an error): never prompt on the back of that.
        var recentFailureOrReauth: Bool
        /// Separate calendar days the app has been opened while signed in.
        var distinctOpenDays: Int
        /// The app version (CFBundleShortVersionString) the prompt was last made for, or nil if never.
        var lastPromptedVersion: String?
        /// This build's app version.
        var currentVersion: String
    }

    /// Whether to ask the system for a review now. True only in the eligible case; false for every excluded one.
    static func shouldRequestReview(_ i: Inputs) -> Bool {
        guard i.isSignedIn, !i.isDemo else { return false }
        guard i.hasVehicle, i.hasRecordedActivity else { return false }
        guard !i.recentFailureOrReauth else { return false }
        guard i.distinctOpenDays >= minDistinctOpenDays else { return false }
        guard i.lastPromptedVersion != i.currentVersion else { return false }
        return true
    }
}
