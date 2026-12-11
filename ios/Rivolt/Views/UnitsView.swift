import SwiftUI

/// Units: miles or kilometres, and °F or °C (or following the distance). They are the account's, so the web and the phone agree.
struct UnitsView: View {
    @Environment(AppState.self) private var state
    @Environment(\.dismiss) private var dismiss
    @Environment(\.inSettings) private var inSettings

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
                Text("Distance").themeText(.subline, color: Theme.textTertiary).accessibilityAddTraits(.isHeader)
                UnitsChoice(title: "Distance", options: [("mi", "Miles"), ("km", "Kilometres")], selection: $distance, identifier: "units-distance")
            }
            VStack(alignment: .leading, spacing: 2 * Theme.unit) {
                Text("Temperature").themeText(.subline, color: Theme.textTertiary).accessibilityAddTraits(.isHeader)
                UnitsChoice(title: "Temperature", options: Temperature.allCases.map { ($0, $0.title) }, selection: $temperature, identifier: "units-temperature")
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

/// The choices for one setting. A segmented control keeps its small system text at any Dynamic Type size, so at accessibility sizes the choices are
/// stacked, one per line, in the scaled text, each a whole-width button with a tick on the one in force.
private struct UnitsChoice<Value: Hashable>: View {
    let title: String
    let options: [(value: Value, title: String)]
    @Binding var selection: Value
    let identifier: String
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        if typeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 2 * Theme.unit) {
                ForEach(options.indices, id: \.self) { i in
                    let option = options[i]
                    Button { selection = option.value } label: {
                        HStack(alignment: .firstTextBaseline, spacing: 2 * Theme.unit) {
                            Text(option.title).themeText(.value, color: Theme.textPrimary)
                                .multilineTextAlignment(.leading).fixedSize(horizontal: false, vertical: true)
                                .frame(maxWidth: .infinity, alignment: .leading)
                            Image(systemName: "checkmark").foregroundStyle(Theme.accent).opacity(selection == option.value ? 1 : 0).accessibilityHidden(true)
                        }
                        .padding(3 * Theme.unit)
                        .background(selection == option.value ? Theme.card : Color.clear, in: RoundedRectangle(cornerRadius: 12))
                        .overlay(RoundedRectangle(cornerRadius: 12).stroke(Theme.border))
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityAddTraits(selection == option.value ? .isSelected : [])
                    .accessibilityIdentifier("\(identifier)-\(i)")
                }
            }
        } else {
            Picker(title, selection: $selection) {
                ForEach(options.indices, id: \.self) { Text(options[$0].title).tag(options[$0].value) }
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier(identifier)
        }
    }
}
