import SwiftUI

/// The first-run setup (first screen §3): home, the electricity price, notifications. Every step has "Not now", nothing is saved until a
/// button says so, and every answer can be changed later in Settings. Shown once, over Now, for a connected truck that has no home or no
/// home rate yet; closing it or finishing the last step remembers that.
struct SetupSheetHost: ViewModifier {
    @Environment(AppState.self) private var state
    let vehicleID: String?
    @State private var model = SetupModel()
    @State private var shown = false

    func body(content: Content) -> some View {
        content
            .task(id: vehicleID) {
                guard let vehicleID, !state.isDemo, !shown else { return }
                await model.start(source: state.client, vehicleID: vehicleID)
                if model.needed == true, !model.finished { shown = true }
            }
            .sheet(isPresented: $shown, onDismiss: { if !model.finished { model.finish() } }) {
                SetupSheetView(model: model).followsAppearance()
            }
    }
}

extension View {
    /// Offers the setup sheet over this screen when the account has something left to set.
    func setupSheet(vehicleID: String?) -> some View { modifier(SetupSheetHost(vehicleID: vehicleID)) }
}

struct SetupSheetView: View {
    @Environment(AppState.self) private var state
    @Environment(\.dismiss) private var dismiss
    let model: SetupModel
    @State private var typed = ""
    @State private var own = false
    @FocusState private var typing: Bool

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 4 * Theme.unit) {
                    Text("Step \(model.stepNumber) of \(model.stepCount). Each one is optional and can be changed later in Settings.")
                        .themeText(.caption, color: Theme.textTertiary)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("setup.progress")
                    switch model.step {
                    case .home: homeStep
                    case .price: priceStep
                    case .notify: notifyStep
                    }
                    if let e = model.error {
                        Text(e).themeText(.subline, color: Theme.estimate).fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("setup.error")
                    }
                }
                .padding(4 * Theme.unit)
                .frame(maxWidth: .infinity, alignment: .leading)
                .id(model.step)  // each step starts at its top, not where the last one was scrolled
            }
            .themePage()
            .navigationTitle("Set up Rivolt")
            .navigationBarTitleDisplayMode(.inline)
            .toolbarBackground(Theme.bar, for: .navigationBar)
            .toolbarBackground(.visible, for: .navigationBar)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Close") { model.finish(); dismiss() }
                        .font(Theme.sans(ThemeTokens.typeValue, .medium)).tint(Theme.accent)
                        .accessibilityIdentifier("setup.close")
                }
            }
        }
        .accessibilityIdentifier("setup.sheet")
        .onChange(of: model.finished) { _, done in if done { dismiss() } }
    }

    private func next() { model.advance() }

    // MARK: Home

    @ViewBuilder private var homeStep: some View {
        if model.homeIsSet {
            Text("Home").themeText(.label)
            Text("Home is set\(model.home?.address.flatMap { $0.isEmpty ? nil : ": \($0)" } ?? ""). You can change it in Settings.")
                .themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("setup.home.done")
            Button(action: next) { Text("Next").frame(maxWidth: .infinity) }.buttonStyle(ThemeButtonStyle())
        } else if let t = model.truck {
            Text("Is your truck at home now?").themeText(.value, color: Theme.textPrimary)
            ParkedMap(lat: t.lat, lon: t.lon, label: nil)
            Text(model.place?.line ?? (model.placeLoading ? "Looking up the place…" : "The truck's current position"))
                .themeText(.value, color: Theme.textPrimary).fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("setup.home.place")
            Text("Home is where Rivolt tells home charges from away ones. It is saved exactly as the pin shows, and nothing is saved until you tap the button.")
                .themeText(.caption, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
            Button { Task { await model.saveHome(source: state.client) } } label: { Text("Set home here").frame(maxWidth: .infinity) }
                .buttonStyle(ThemeButtonStyle()).disabled(model.busy)
                .accessibilityIdentifier("setup.home.set")
            Button(action: next) { Text("Not now").frame(maxWidth: .infinity) }.buttonStyle(ThemeSecondaryButtonStyle())
                .accessibilityIdentifier("setup.home.skip")
        } else {
            Text("Home").themeText(.label)
            Text(model.placeLoading ? "Looking for the truck…" : "The truck hasn't reported a position yet. Set home later in Settings.")
                .themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
            Button(action: next) { Text("Next").frame(maxWidth: .infinity) }.buttonStyle(ThemeButtonStyle())
                .accessibilityIdentifier("setup.home.skip")
        }
    }

    // MARK: Price

    @ViewBuilder private var priceStep: some View {
        Group {
            if model.rateIsSet, let r = model.rates {
                Text("Electricity price").themeText(.label)
                Text("Your home rate is \(SetupLogic.rateText(r.homePricePerKwh, currency: model.currency))\(r.homePriceSource == "state_average" ? " (the state average, an estimate)" : ""). You can change it in Settings.")
                    .themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("setup.price.done")
                Button(action: next) { Text("Next").frame(maxWidth: .infinity) }.buttonStyle(ThemeButtonStyle())
            } else {
                Text("What do you pay for electricity at home?").themeText(.value, color: Theme.textPrimary)
                Text("Used to price your home charges. Charges recorded before you set a rate stay unpriced.")
                    .themeText(.caption, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
                if let o = model.offer, !own { offerCard(o) } else { ownForm }
            }
        }
        .task { await model.loadOffer(source: state.client) }
    }

    private func offerCard(_ o: StatePrice) -> some View {
        VStack(alignment: .leading, spacing: 2 * Theme.unit) {
            HStack(spacing: 2 * Theme.unit) {
                Text(SetupLogic.rateText(o.pricePerKwh, currency: o.currency)).themeText(.value, color: Theme.textPrimary)
                Text("estimated").themeText(.caption, color: Theme.textSecondary)
                    .padding(.horizontal, 6).padding(.vertical, 1)
                    .overlay(Capsule().strokeBorder(Theme.border, lineWidth: 1))
            }
            .accessibilityIdentifier("setup.price.offer")
            Text("The \(o.name) average. \(SetupLogic.citation(o)).").themeText(.caption, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            if let url = URL(string: o.source.url) { Link("Source", destination: url).font(Theme.sans(ThemeTokens.typeCaption, .regular)) }
            Text("Charges priced with it are marked estimated in Money until you enter your own rate.")
                .themeText(.caption, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
            Button { Task { await model.useStateAverage(source: state.client) } } label: {
                Text("Use \(SetupLogic.rateText(o.pricePerKwh, currency: o.currency))").frame(maxWidth: .infinity)
            }
            .buttonStyle(ThemeButtonStyle()).disabled(model.busy).accessibilityIdentifier("setup.price.use")
            Button { own = true } label: { Text("Enter mine").frame(maxWidth: .infinity) }
                .buttonStyle(ThemeSecondaryButtonStyle()).accessibilityIdentifier("setup.price.own")
            Button(action: next) { Text("Not now").frame(maxWidth: .infinity) }.buttonStyle(ThemeSecondaryButtonStyle())
                .accessibilityIdentifier("setup.price.skip")
        }
        .themeCard()
    }

    @ViewBuilder private var ownForm: some View {
        Text("Price per kWh (\(model.currency))").themeText(.label)
        TextField("0.14", text: $typed)
            .keyboardType(.decimalPad).focused($typing)
            .textFieldStyle(.roundedBorder).frame(maxWidth: 160)
            .accessibilityIdentifier("setup.price.field")
        if model.offer == nil {
            Text(model.homeIsSet ? "There is no state average to offer for this home, so type your rate." : "Set a home first to see your state's average, or type your rate.")
                .themeText(.caption, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
        }
        Button { Task { await model.saveOwn(typed, source: state.client) } } label: { Text("Save rate").frame(maxWidth: .infinity) }
            .buttonStyle(ThemeButtonStyle()).disabled(model.busy || typed.trimmingCharacters(in: .whitespaces).isEmpty)
            .accessibilityIdentifier("setup.price.save")
        Button(action: next) { Text("Not now").frame(maxWidth: .infinity) }.buttonStyle(ThemeSecondaryButtonStyle())
            .accessibilityIdentifier("setup.price.skip")
    }

    // MARK: Notifications

    @ViewBuilder private var notifyStep: some View {
        let n = state.notifications
        Text("Know when charging is done").themeText(.value, color: Theme.textPrimary)
        if !n.offered {
            Text("This server doesn't send notifications to the app.").themeText(.value, color: Theme.textBody)
            Button { model.finish() } label: { Text("Done").frame(maxWidth: .infinity) }.buttonStyle(ThemeButtonStyle())
                .accessibilityIdentifier("setup.done")
        } else if n.isOn {
            Text("Notifications are on for this iPhone: charging finished, anomaly detected and software updates. Change them in Settings.").themeText(.value, color: Theme.textBody)
                .fixedSize(horizontal: false, vertical: true).accessibilityIdentifier("setup.notify.on")
            Button { model.finish() } label: { Text("Done").frame(maxWidth: .infinity) }.buttonStyle(ThemeButtonStyle())
                .accessibilityIdentifier("setup.done")
        } else {
            Text("Rivolt will tell you when a charge finishes, when an anomaly is detected and when a software update is ready. You can switch each one off, and add others, in Settings.")
                .themeText(.value, color: Theme.textBody).fixedSize(horizontal: false, vertical: true)
            if n.authorization == .denied {
                Text("Notifications are off for Rivolt in this iPhone's Settings. Turn them on there, then come back to Rivolt's Settings.")
                    .themeText(.caption, color: Theme.textTertiary).fixedSize(horizontal: false, vertical: true)
            } else {
                Button { Task { await n.turnOn() } } label: { Text("Tell me when charging finishes").frame(maxWidth: .infinity) }
                    .buttonStyle(ThemeButtonStyle()).accessibilityIdentifier("setup.notify.turnon")
            }
            Button { n.dismissPrompt(); model.finish() } label: { Text("Not now").frame(maxWidth: .infinity) }
                .buttonStyle(ThemeSecondaryButtonStyle()).accessibilityIdentifier("setup.notify.skip")
        }
    }
}
