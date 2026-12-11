import SwiftUI

/// Units: miles or kilometres, and °F or °C (or following the distance). They are the account's, so the web and the phone agree.
struct UnitsView: View {
    @Environment(AppState.self) private var state
    @Environment(\.dismiss) private var dismiss
    @Environment(\.inSettings) private var inSettings
    @Environment(\.dynamicTypeSize) private var typeSize

    enum Temperature: String, CaseIterable, Identifiable {
        case auto, c, f
        var id: String { rawValue }
        var title: String { self == .auto ? "Follow distance" : self == .c ? "°C" : "°F" }
    }

    @State private var distance = DisplayUnits.distanceMetric ? "km" : "mi"
    @State private var temperature = DisplayUnits.temperatureFollowsDistance ? Temperature.auto : (DisplayUnits.celsius ? .c : .f)
    @State private var failed = false

    var body: some View {
        ScrollView {
        VStack(alignment: .leading, spacing: 5 * Theme.unit) {
            if !inSettings {
                Text("Units").font(Theme.sans(ThemeTokens.typeHeadline, .semibold, relativeTo: .title3)).foregroundStyle(Theme.textPrimary).accessibilityAddTraits(.isHeader)
            }
            Text("Saved to your account, so the web and the iPhone app agree.").themeText(.value, color: Theme.textBody)
                .fixedSize(horizontal: false, vertical: true)
            VStack(alignment: .leading, spacing: 2 * Theme.unit) {
                Text("Distance").themeText(.subline, color: Theme.textTertiary)
                Picker("Distance", selection: $distance) {
                    Text("Miles").tag("mi")
                    Text("Kilometres").tag("km")
                }
                .unitsPickerStyle(large: typeSize.isAccessibilitySize)
                .accessibilityIdentifier("units-distance")
            }
            VStack(alignment: .leading, spacing: 2 * Theme.unit) {
                Text("Temperature").themeText(.subline, color: Theme.textTertiary)
                Picker("Temperature", selection: $temperature) {
                    ForEach(Temperature.allCases) { Text($0.title).tag($0) }
                }
                .unitsPickerStyle(large: typeSize.isAccessibilitySize)
                .accessibilityIdentifier("units-temperature")
            }
            if failed {
                Text("That didn't save. Check your connection and try again.").themeText(.subline, color: Theme.estimate)
            }
            if !inSettings { Button("Done") { dismiss() }.buttonStyle(ThemeButtonStyle()) }
        }
        .padding(6 * Theme.unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        }
        // Scrolls, so at large text the first line is not stuck under the title in a half-height sheet; and the sheet can be pulled up.
        .themePage()
        .presentationDetents([.medium, .large])
        .navigationTitle(inSettings ? "Units" : "")
        .navigationBarTitleDisplayMode(.inline)
        .onDisappear { state.unitsScreenClosed() }
        .onChange(of: distance) { _, new in save(distance: new) }
        .onChange(of: temperature) { _, new in save(temperature: new.rawValue) }
    }

    private func save(distance: String? = nil, temperature: String? = nil) {
        Task {
            let ok = await state.setUnits(distance: distance, temperature: temperature)
            failed = !ok
            if !ok {
                // Show what is really in force.
                self.distance = DisplayUnits.distanceMetric ? "km" : "mi"
                self.temperature = DisplayUnits.temperatureFollowsDistance ? .auto : (DisplayUnits.celsius ? .c : .f)
            }
        }
    }
}

private extension View {
    /// Segmented controls keep their small system text at any Dynamic Type size, so at accessibility sizes the choices go in a menu, whose current
    /// value is shown in the scaled text (as the Appearance control does).
    @ViewBuilder func unitsPickerStyle(large: Bool) -> some View {
        if large {
            self.pickerStyle(.menu).tint(Theme.textSecondary).font(Theme.sans(ThemeTokens.typeValue, .medium, relativeTo: .body))
        } else {
            self.pickerStyle(.segmented)
        }
    }
}
