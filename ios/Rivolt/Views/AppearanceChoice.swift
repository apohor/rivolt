import SwiftUI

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

/// The chosen appearance, applied live. A sheet is its own presentation and does not always take a change made under it from the app
/// root's `preferredColorScheme`, so the root and every sheet (and what a sheet pushes) read the same setting through this one modifier.
private struct FollowsAppearance: ViewModifier {
    @AppStorage(AppearanceChoice.storageKey) private var appearance = AppearanceChoice.defaultChoice

    func body(content: Content) -> some View {
        content.preferredColorScheme(appearance.scheme)
    }
}

extension View {
    func followsAppearance() -> some View { modifier(FollowsAppearance()) }
}
