import SwiftUI
import UIKit

/// The account menu's Appearance switch: follow the phone, or stay light or dark. Saved on this iPhone only. Dark until the user picks
/// another (Auto is saved as "system", so a phone that chose it keeps following the system).
/// The widgets and the Live Activity follow the system appearance (iOS gives them no app-side override).
enum AppearanceChoice: String, CaseIterable, Identifiable {
    case system, light, dark

    static let storageKey = "rivolt.appearance"

    /// The appearance before the user picks one. iOS only: the web keeps Auto as its default (web/src/lib/theme.ts).
    static let defaultChoice = AppearanceChoice.dark

    var id: String { rawValue }

    /// "Auto" with the theme switch (design_preview key theme_switch), "System" without.
    func title(themeSwitch: Bool) -> String {
        switch self {
        case .system: return themeSwitch ? "Auto" : "System"
        case .light: return "Light"
        case .dark: return "Dark"
        }
    }

    var title: String {
        switch self {
        case .system: return "System"
        case .light: return "Light"
        case .dark: return "Dark"
        }
    }

    /// Nil leaves the choice to the system.
    var scheme: ColorScheme? {
        switch self {
        case .system: return nil
        case .light: return .light
        case .dark: return .dark
        }
    }
}

/// Auto / Light / Dark as one segmented control, shown only with the theme switch (design_preview key theme_switch); where the text is too large for three segments it becomes a menu.
struct AppearancePicker: View {
    @AppStorage(AppearanceChoice.storageKey) private var appearance = AppearanceChoice.defaultChoice
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        if typeSize.isAccessibilitySize {
            Picker("Appearance", selection: $appearance) {
                ForEach(AppearanceChoice.allCases) { Text($0.title(themeSwitch: true)).tag($0) }
            }
            .pickerStyle(.menu)
            .tint(Theme.textSecondary)
            .accessibilityIdentifier("appearance-picker")
        } else {
            Picker("Appearance", selection: $appearance) {
                ForEach(AppearanceChoice.allCases) { Text($0.title(themeSwitch: true)).tag($0) }
            }
            .pickerStyle(.segmented)
            .accessibilityLabel("Appearance")
            .accessibilityIdentifier("appearance-picker")
        }
    }
}

/// The chosen appearance, applied live, through the windows' own override (`overrideUserInterfaceStyle`), which the root and every
/// sheet (and what a sheet pushes) inherit. Not `preferredColorScheme`: a sheet that once had Light or Dark forced through it keeps that
/// scheme when the value goes back to nil (Auto), so an open Settings sheet stayed light or dark after Auto was picked and stopped
/// following the phone (6 of 7 tries on the simulator, Dec 11). Passing the phone's own scheme instead of nil did not work either: the
/// window scene never reported the phone's flips while the app forced a scheme, so Auto stuck on the last one shown. The window's override
/// has neither problem: `.unspecified` hands the phone's appearance back to everything under it, open sheets included.
private struct FollowsAppearance: ViewModifier {
    @AppStorage(AppearanceChoice.storageKey) private var appearance = AppearanceChoice.defaultChoice

    func body(content: Content) -> some View {
        content
            .onAppear { AppearanceWindows.apply(appearance) }
            .onChange(of: appearance) { _, choice in AppearanceWindows.apply(choice, animated: true) }
    }
}

extension AppearanceChoice {
    /// The window override for this choice: Auto is `.unspecified`, so the window follows the phone.
    var interfaceStyle: UIUserInterfaceStyle {
        switch self {
        case .system: return .unspecified
        case .light: return .light
        case .dark: return .dark
        }
    }
}

/// Sets the chosen appearance on the app's windows (every scene), which is what the root and all presented sheets inherit.
@MainActor
enum AppearanceWindows {
    /// `animated`: a change the user made plays the circular reveal from the control they used (ThemeReveal); the first apply at launch is instant.
    static func apply(_ choice: AppearanceChoice, animated: Bool = false) {
        apply(choice, animated: animated, in: UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows))
    }

    static func apply(_ choice: AppearanceChoice, animated: Bool, in windows: [UIWindow]) {
        for window in windows { TouchOrigin.shared.install(on: window) }
        guard animated else { return apply(choice, to: windows) }
        // Every open view that follows the appearance (the root and each sheet) reports the same change: only the first one plays the reveal.
        if windows.allSatisfy({ $0.overrideUserInterfaceStyle == choice.interfaceStyle }) { return }
        let key = windows.first(where: \.isKeyWindow) ?? windows.first
        for window in windows where window !== key { ThemeReveal.finish(window) }
        ThemeReveal.run(on: key, origin: key.map { TouchOrigin.shared.origin(in: $0) } ?? .zero) { apply(choice, to: windows) }
    }

    static func apply(_ choice: AppearanceChoice, to windows: [UIWindow]) {
        for window in windows where window.overrideUserInterfaceStyle != choice.interfaceStyle {
            window.overrideUserInterfaceStyle = choice.interfaceStyle
        }
    }
}

extension View {
    func followsAppearance() -> some View { modifier(FollowsAppearance()) }
}
