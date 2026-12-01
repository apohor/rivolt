import SwiftUI
import UIKit

/// The Now card, as the web's hero: the vehicle and what it is doing with a status pill, the battery as an arc gauge
/// beside the figures that matter right now (the charge limit while charging, the speed while driving, the range), a
/// Power and Time left readout while charging, and how fresh it all is. A glow only while it is live. Read-only.
/// Units follow the phone's locale. `clock` is injected so previews and the CI snapshot render the same text every time.
struct NowCard: View {
    let vehicle: Vehicle
    let summary: NowSummary
    var clock: Date = Self.defaultClock
    /// The real time, or RIVOLT_UITEST_CHARGE_NOW in a debug fixture run (the parity shots, so elapsed, rate and clock times equal the web stub's).
    static var defaultClock: Date {
        #if DEBUG
        if let pinned = ProcessInfo.processInfo.environment["RIVOLT_UITEST_CHARGE_NOW"], let at = ISO8601DateFormatter().date(from: pinned) { return at }
        #endif
        return .now
    }
    /// Home, Away or Fast from the latest charge's ledger place, when it is known (no location is used for it).
    var place: String?
    /// The charge in progress and the drive in progress, from their live reads; they add the cost so far and the trip.
    var session: LiveSession?
    var liveDrive: LiveDrive?
    /// The server's row for the charge in progress, for its cost so far.
    var charge: ChargeBrief?
    /// The redesigned hero (design_preview key now_v2): Rivian's picture of the truck beside
    /// the range, one line for the cabin and outside temperatures. Without the key the card is the one it always was.
    var v2 = false
    var images: [VehicleImage]?
    /// "Full charge today X", the user's own range at today's temperature (the server's cold-range answer), in the display unit.
    var fullChargeRange: Int?
    /// Opens the Live screen (the web's Live button on the hero), with the Now redesign.
    var onLive: (() -> Void)?
    /// The state slot under the gauge (design_preview key now_slot, with the redesign): `/now` for the drive and the weather, and the truck's
    /// position when `/now` has none. Without the key the picture stays.
    var slotOn = false
    var snapshot: NowSnapshot?
    /// The truck's position from the state read (when `/now` has none), the saved home, and the gear and drive mode for the driving chips.
    var truckFix: (lat: Double, lon: Double)?
    var home: NowSlotModel.Home?
    var gear: String?
    var driveMode: String?
    /// The calmer hero (design_preview key ios_now_tidy): the status chip sits in the card beside the Live button, and a driving truck with a
    /// destination shows it (the trip and the route map) here too.
    var tidy = false
    var chip: String?
    var chipTone: ThemePill.Tone = .neutral
    var destination: LiveDestination?
    /// The charging graph (design_preview key now_charge_graph, with ios_now_tidy and now_slot): the stored samples of the open charge, the card in the
    /// soft look, and the pack temperature from the newest sample. Nil without the key.
    var chargeSeries: NowChargeSeriesModel?
    /// The parked graph (design_preview key now_parked_graph, with ios_now_tidy and now_slot): the last 24 hours of the battery on a parked, plugged
    /// or asleep truck. Nil without the key; a series with no line to draw leaves the card as it was.
    var parkedSeries: NowParkedSeriesModel?
    /// The driving graph (design_preview key now_drive_graph, with ios_now_tidy and now_slot): the stored samples of the drive in progress. Nil without
    /// the key; a drive too short to draw leaves the card as it was.
    var driveSeries: NowDriveSeriesModel?

    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(\.colorScheme) private var colorScheme
    @Environment(AppState.self) private var appState: AppState?
    @ScaledMetric(relativeTo: .largeTitle) private var gaugeWidth = CGFloat(ThemeTokens.gaugeSize)
    @State private var outsideInfo = false
    @State private var cardWidth: CGFloat = 0

    private var offline: Bool { summary.presence == .offline }
    private var charging: Bool { summary.kind == .charging && !offline }
    private var driving: Bool { summary.kind == .driving && !offline }
    private var plugged: Bool { summary.kind == .plugged && !offline }
    private var isLive: Bool { summary.presence == .live && summary.freshness != .needsReconnect && summary.freshness != .paused }
    /// Under 10%, as on the web.
    private var critical: Bool { Self.isCritical(summary) }

    private var liveKind: ThemeLive {
        guard isLive else { return .none }
        return charging ? .charging : driving ? .driving : .none
    }

    private var tone: ThemeGaugeTone {
        if offline { return .idle }
        return critical ? .critical : .ok
    }

    var body: some View {
        if v2 { heroV2 } else { classic }
    }

    private var classic: some View {
        VStack(alignment: .leading, spacing: 16) {
            header
            gaugeRow
            if charging || driving || summary.outsideTempC != nil || summary.liveComfort != nil || summary.liveInstall != nil { detailRows }
            Text(footer).themeText(.subline)
        }
        .themeHero(live: liveKind, critical: critical)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken)
    }

    // MARK: The redesigned hero (now_v2)

    /// The slot's content, only while the data is current (a stale or offline card keeps the picture), except for a sleeping truck.
    private var slot: NowSlotModel? {
        guard slotOn, NowSlotModel.shown(summary: summary) else { return nil }
        let fix = NowSlotModel.fix(snapshot: snapshot, truck: truckFix)
        return NowSlotModel.make(summary: summary, snapshot: snapshot, session: session, charge: charge, liveDrive: liveDrive, fix: fix,
                                 home: home, gear: gear, mode: driveMode, soft: soft, parkedGraph: parkedSoft, clock: clock)
    }

    /// The charging card in its soft look: the key on, the slot and the calm hero showing, a charge in progress.
    private var soft: Bool { chargeSeries != nil && slotOn && tidy && charging }

    /// The parked card in its soft look: the key on, the slot and the calm hero showing, a parked, plugged or sleeping truck with a line to draw.
    private var parkedSoft: Bool { parkedModel != nil }

    /// The map is gone with the graph, and also while the graph's answer is awaited, so the card does not open on a map and then collapse to one line.
    private var parkedNoMap: Bool {
        if parkedSoft { return true }
        guard tidy, slotOn, !charging, !driving, [.parked, .plugged, .asleep].contains(summary.kind) || summary.sleeping, let m = parkedSeries else { return false }
        return !m.settled || (m.vehicleID != nil && m.vehicleID != vehicle.id)
    }

    /// The parked graph's numbers; the ring's value is the end label.
    private var parkedModel: NowParkedGraphModel? {
        guard tidy, slotOn, !charging, !driving, [.parked, .plugged, .asleep].contains(summary.kind) || summary.sleeping,
              let series = parkedSeries?.series else { return nil }
        return NowParkedGraphModel.make(series: series, nowPct: summary.socPct, metric: NowFormat.usesMetric)
    }

    /// The graph's numbers, from the stored samples and the figures the card shows (the ring's value is the end label).
    private var graphModel: NowChargeGraphModel? {
        guard let series = chargeSeries, let soc = summary.socPct else { return nil }
        let eta = summary.chargeEta.map { Double($0.minutes) / 60 }
        return NowChargeGraphModel.make(series: series.series, startPct: series.startPct, nowPct: soc, target: summary.chargeTargetPct, etaHours: eta, powerKw: summary.chargePowerKw, packC: chargeSeries?.packTempC(now: clock), now: clock)
    }

    /// The driving graph's numbers; the ring's value is the change's end.
    private var driveModel: NowDriveGraphModel? {
        guard tidy, slotOn, driving, isLive, let series = driveSeries, let start = series.startedAt else { return nil }
        return NowDriveGraphModel.make(samples: series.samples, startedAt: start, nowPct: summary.socPct, metric: NowFormat.usesMetric)
    }

    /// The drive's own start while it is on and there is not yet a line to draw: the graph's frame is there with "Drive just started".
    private var driveStart: Date? {
        guard tidy, slotOn, driving, isLive, driveModel == nil else { return nil }
        return driveSeries?.startedAt
    }

    private var heroV2: some View {
        let slot = self.slot
        let drive = driveModel
        let start = driveStart
        // The slot carries the session and the drive; the rows stay for the comfort and install lines (and all of them under the picture).
        let sessionRows = slot == nil || slot?.isParked == true
        let showRows = (driving && sessionRows) || summary.liveInstall != nil || !(summary.liveComfort?.lineText.isEmpty ?? true) || (chargingRowsV2 && sessionRows)
        return VStack(alignment: .leading, spacing: soft ? 8 : 12) {
            if tidy, let chip = tidyChip.map({ soft ? Self.softChip($0, wide: cardWidth >= Self.wideCard) : $0 }) {
                // Beside the chip when both fit on one line; on their own rows when the text is large or the chip does not leave room, so the word never wraps or goes.
                let beside = HStack(alignment: .center, spacing: 8) {
                    ThemePill(text: chip, tone: chipTone, identifier: "now-chip", oneLine: true).layoutPriority(1)
                    if let onLive { Spacer(minLength: 0); liveButton(onLive) } else { Spacer(minLength: 0) }
                }
                let stacked = VStack(alignment: .leading, spacing: 8) {
                    ThemePill(text: chip, tone: chipTone, identifier: "now-chip", oneLine: true).layoutPriority(1)
                    if let onLive { liveButton(onLive) }
                }
                if typeSize.isAccessibilitySize { stacked } else { ViewThatFits(in: .horizontal) { beside; stacked } }
            } else if let onLive { HStack { Spacer(minLength: 0); liveButton(onLive) } }
            VStack(alignment: .leading, spacing: soft ? 8 : 12) {
                heroGaugeV2(pictureShown: slot == nil)
                if parkedSoft, let line = subline { Text(line).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true) }
                // Now keeps the drive's summary (speed, figures, graph with the destination line); the route map and the destination block are Live's,
                // so the two screens no longer show the same frame. Without a graph the destination is one block of text, no map.
                if tidy, driving, isLive, let destination, destination.hasFix, (drive == nil && start == nil) || slot == nil {
                    Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true)
                    NowDestinationBlock(destination: destination)
                }
                if let slot {
                    // The rule between the gauge and the slot, as the web's.
                    Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true)
                    if let parked = parkedModel, slot.isParked {
                        NowParkedGraph(model: parked)
                        Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true)
                    }
                    // The charging card: the graph first, the session's figures after it (as the web's phone card).
                    if soft { NowChargeGraph(model: graphModel); Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true) }
                    NowSlotView(model: slot, soft: soft, noMap: parkedNoMap, pulse: pulseState)
                    if let drive, !slot.isParked {
                        Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true)
                        NowDriveGraph(model: drive, destination: isLive ? destination.flatMap { $0.hasFix ? NowDriveGraphModel.destinationLine($0) : nil } : nil)
                    }
                    if let start, !slot.isParked {
                        Rectangle().fill(Theme.border).frame(height: 1).accessibilityHidden(true)
                        NowDriveStart(since: "since \(start.formatted(date: .omitted, time: .shortened))", speedUnit: NowFormat.usesMetric ? "km/h" : "mph",
                                      justStarted: NowDriveGraphModel.justStarted(startedAt: start, now: clock),
                                      destination: destination.flatMap { $0.hasFix ? NowDriveGraphModel.destinationLine($0) : nil })
                    }
                }
                if let line = subline, !parkedSoft, slot == nil || slot?.isParked == true { Text(line).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true) }
                if showRows { detailRows }
                if let note = freshnessNote { Text(note).themeText(.subline) }
            }
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(spoken)
            // Outside the combined element above, so VoiceOver reaches the (i) button and the note it opens.
            if temperaturesLine(outside: !(slot?.isParked ?? false)) != nil { temperatures(outside: !(slot?.isParked ?? false)) }
        }
        .themeHero(live: liveKind, critical: critical)
        .background(GeometryReader { g in Color.clear.onAppear { cardWidth = g.size.width }.onChange(of: g.size.width) { cardWidth = $1 } })
    }

    /// The status chip with the key on. While the charging card is shown it carries the power and the finish time, so the chip is just the state.
    private var tidyChip: String? {
        Self.tidyChip(chip, kind: summary.kind, chargingCardShown: slot != nil, soft: soft)
    }

    static func tidyChip(_ chip: String?, kind: NowSnapshot.State, chargingCardShown: Bool, soft: Bool = false) -> String? {
        guard let chip else { return nil }
        return kind == .charging && chargingCardShown && !soft ? "Charging" : chip
    }

    /// A card this wide or wider (a 431 pt screen less the page margins, as the web's breakpoint) keeps the finish time in the chip.
    static let wideCard: CGFloat = 399

    /// "Charging · 11 kW · done by 3:24 PM" in full on a wide card; without the finish time on a narrow one (the card says it in its own line).
    static func softChip(_ chip: String, wide: Bool) -> String {
        guard !wide, let r = chip.range(of: " · done by ") else { return chip }
        return String(chip[..<r.lowerBound])
    }


    /// The pill that opens Live: a bordered button with a pulse dot while charging or driving, as the web's. The word stays on one line.
    private func liveButton(_ action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: 8) {
                if (charging || driving) && isLive { PulseDot(pulsing: charging && pulseOn) }
                Text("Live").font(Theme.sans(ThemeTokens.typeSubline, .medium, relativeTo: .footnote)).foregroundStyle(Theme.textPrimary)
                    .lineLimit(1).fixedSize(horizontal: true, vertical: false)
                Image(systemName: "chevron.right").font(.caption.weight(.bold)).foregroundStyle(Theme.textSecondary)
            }
            .padding(.horizontal, 16).frame(minWidth: 44, minHeight: 44)
            .background(Theme.card, in: Capsule())
            .overlay(Capsule().strokeBorder(Theme.borderStrong, lineWidth: 1))
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Live")
        .accessibilityHint("Opens the live telemetry")
        .accessibilityIdentifier("now-live-link")
    }

    /// Charging to the limit and what that buys, or the user's own full-charge range; as the web's hero.
    var subline: String? {
        if charging {
            guard let limit = summary.chargeTargetPct else { return nil }
            var text = "Charging to \(Int(limit.rounded()))%"
            if let soc = summary.socPct, soc > 0, let km = summary.rangeKm {
                let atLimit = km / soc * limit
                text += " · \(Int((NowFormat.usesMetric ? atLimit : atLimit / 1.609344).rounded())) \(NowFormat.usesMetric ? "km" : "mi") when done"
            }
            return text
        }
        guard let full = fullChargeRange else { return nil }
        return "Full charge today \(full) \(NowFormat.usesMetric ? "km" : "mi")"
    }

    /// The chip already says the state and since when, so the footer shows only when the picture is old or the link is down.
    private var freshnessNote: String? {
        (offline || summary.presence == .stale || summary.freshness == .needsReconnect || summary.freshness == .paused) ? footer : nil
    }

    /// Added and Cost so far remain while charging; Power and Time left repeat the chip.
    private var chargingRowsV2: Bool {
        charging && (summary.chargeAddedPct != nil || ChargingDetail.make(summary: summary, session: session, charge: charge)?.cost != nil)
    }

    private var carURL: URL? { VehiclePicture.forNow(images, kind: offline ? .unknown : summary.kind, powerKw: summary.chargePowerKw, light: colorScheme == .light, plugPicture: plugAnim) }

    /// Rivian's picture; with none, or one that fails to load, the drawn truck of the web's Now card (`CarSketch`) takes its place.
    private func car(maxHeight: CGFloat) -> some View {
        Group {
            if let url = carURL {
                LoadedPicture(url: url) { phase in
                    switch phase {
                    case .loaded(let image): Self.carImage(image, maxHeight: maxHeight)
                    case .failed: sketch(maxHeight: maxHeight)
                    case .loading: Color.clear.frame(height: 1)
                    }
                }
            } else {
                sketch(maxHeight: maxHeight)
            }
        }
        // Ideal width 0: the picture takes the room it is given and never decides the ring-beside-range fit by its natural width.
        .frame(minWidth: 0, idealWidth: 0, maxWidth: .infinity, alignment: .leading)
        .plugPicture(PlugPicture.state(kind: offline ? .unknown : summary.kind, powerKw: summary.chargePowerKw, enabled: plugAnim))
    }

    private func sketch(maxHeight: CGFloat) -> some View {
        CarSketch(model: vehicle.model, charging: charging)
            .frame(maxWidth: .infinity, maxHeight: maxHeight, alignment: .leading)
    }

    /// Zero ideal width keeps a loaded picture out of ViewThatFits' measurement, so the ring-beside-range form is chosen by the text alone.
    static func carImage(_ image: Image, maxHeight: CGFloat) -> some View {
        image.resizable().scaledToFit().frame(minWidth: 0, idealWidth: 0, maxWidth: .infinity, maxHeight: maxHeight, alignment: .leading)
    }

    private var plugAnim: Bool { appState?.designPreview.contains("plug_anim") == true }
    private var pulseOn: Bool { appState?.designPreview.contains("charge_pulse") == true }
    private var pulseState: ChargePulse.State { ChargePulse.state(on: pulseOn, kind: summary.kind, powerKw: summary.chargePowerKw, offline: offline) }

    @ViewBuilder
    private func heroGaugeV2(pictureShown: Bool) -> some View {
        // The ring beside the range when both fit whole; the ring above the range otherwise (large text, a narrow phone): the figure is never cut.
        let stacked = VStack(alignment: .leading, spacing: 8) {
            if pictureShown { car(maxHeight: 128) }
            compactGaugeColumn
            if soft, let line = subline { Text(line).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true) }
        }
        if typeSize.isAccessibilitySize {
            stacked
        } else {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .center, spacing: soft ? 12 : 16) {
                    // The charging card's ring is three quarters of the usual, the range and the limit line beside it on tighter lines.
                    ThemeGauge(value: summary.socPct ?? 0, limit: charging || plugged ? summary.chargeTargetPct : nil, live: charging && isLive, tone: tone, width: soft ? gaugeWidth * 0.75 : gaugeWidth) {
                        HStack(alignment: .firstTextBaseline, spacing: 2) {
                            Text(summary.socPct.map { "\(Int($0.rounded()))" } ?? "–")
                                .themeText(.hero, color: critical ? Theme.critical : (offline || summary.socPct == nil) ? Theme.textTertiary : nil)
                            Text("%").themeText(.value, color: Theme.textSecondary)
                        }
                    }
                    VStack(alignment: .leading, spacing: soft ? 2 : 4) {
                        if pictureShown { car(maxHeight: 96) }
                        if let km = summary.rangeKm {
                            let range = NowFormat.usesMetric ? km : km / 1.609344
                            (Text(NumberText.fixed(range, 0)).font(Theme.sans(ThemeTokens.typeTitle, .semibold, relativeTo: .title2)).foregroundColor(Theme.textPrimary)
                                + Text(" \(NowFormat.usesMetric ? "km" : "mi") range").font(Theme.sans(ThemeTokens.typeSubline, .regular, relativeTo: .footnote)).foregroundColor(Theme.textSecondary))
                                .lineLimit(1)
                        }
                        if soft, let line = subline { Text(line).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true) }
                    }
                }
                stacked
            }
        }
    }

    /// "Cabin 72° · Outside 64°", under a rule; the outside figure is looked up, not measured, and says so on a tap.
    /// The parked slot shows the weather, so the outside figure is left out there.
    private func temperaturesLine(outside: Bool) -> String? {
        var parts: [String] = []
        if let cabin = summary.liveComfort?.cabinValue { parts.append("Cabin \(cabin)") }
        if outside, let t = summary.outsideTempC { parts.append("Outside \(NowComfort.wholeDegrees(celsius: t))") }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    @ViewBuilder
    private func temperatures(outside: Bool) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Rectangle().fill(Theme.border).frame(height: 1)
            HStack(spacing: 0) {
                Text(temperaturesLine(outside: outside) ?? "").themeText(.value, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
                if outside, summary.outsideTempC != nil {
                    Button { outsideInfo.toggle() } label: {
                        Image(systemName: "info.circle").font(.body).foregroundStyle(Theme.textTertiary).frame(width: 44, height: 44)
                    }
                    .padding(.vertical, -12)
                    .accessibilityLabel("About the outside temperature")
                    .accessibilityHint(outsideInfo ? "Hides the note" : "Shows how it is worked out")
                }
            }
            if outside, outsideInfo, summary.outsideTempC != nil {
                Text("Outside is an estimate, looked up from Open-Meteo for your truck's location.").themeText(.caption, color: Theme.textSecondary)
            }
        }
    }

    // MARK: Header

    private var header: some View {
        // At accessibility sizes the status line gets the whole width and wraps (it was cut to "Charging at h…" beside the
        // pill); the pill goes under it.
        let layout = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8)) : AnyLayout(HStackLayout(alignment: .top, spacing: 8))
        return layout {
            VStack(alignment: .leading, spacing: 2) {
                Text(vehicle.name).themeText(.label)
                Text(Self.headline(for: summary, place: place)).themeText(.value).fixedSize(horizontal: false, vertical: true)
            }
            if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
            let pill = Self.pill(for: summary, clock: clock)
            ThemePill(text: pill.text, tone: pill.tone)
        }
    }

    // MARK: Gauge and figures

    private var gaugeRow: some View {
        if typeSize.isAccessibilitySize { return AnyView(compactGaugeColumn) }
        return AnyView(regularGaugeRow)
    }

    /// At accessibility sizes: a smaller gauge (three quarters of the scaled size: the percentage inside is set in the large type) with the figures that answer "how much, how far, how long" directly under
    /// the percentage, one wrapping line each, so range and time left stay on the first screen (the scroll audit: with the
    /// gauge at full text size only the percentage was).
    private var compactGaugeColumn: some View {
        VStack(alignment: .leading, spacing: 8) {
            ThemeGauge(value: summary.socPct ?? 0, limit: charging || plugged ? summary.chargeTargetPct : nil, live: charging && isLive, tone: tone,
                       width: gaugeWidth * 0.75) {
                HStack(alignment: .firstTextBaseline, spacing: 2) {
                    Text(summary.socPct.map { "\(Int($0.rounded()))" } ?? "–")
                        .themeText(.hero, color: critical ? Theme.critical : (offline || summary.socPct == nil) ? Theme.textTertiary : nil)
                    Text("%").themeText(.value, color: Theme.textSecondary)
                }
            }
            if let km = summary.rangeKm {
                let range = NowFormat.usesMetric ? km : km / 1.609344
                compactLine("Range", "\(NumberText.fixed(range, 0)) \(NowFormat.usesMetric ? "km" : "mi")")
            }
            // The slot says the same (when it reaches the limit, the target, the speed).
            let figuresSlot = !(slot?.isParked ?? true)
            if charging, !figuresSlot, let t = timeLeft { compactLine("Time left", t) }
            if charging || plugged, !figuresSlot, let target = summary.chargeTargetPct { compactLine("Charge limit", "\(Int(target.rounded())) %") }
            if driving, !figuresSlot, let kph = summary.speedKph {
                let speed = NowFormat.usesMetric ? kph : kph / 1.609344
                compactLine("Speed", "\(NumberText.fixed(speed, 0)) \(NowFormat.usesMetric ? "km/h" : "mph")")
            }
        }
    }

    /// "Range 202 mi" as one line that wraps as a whole rather than label and value on two rows.
    private func compactLine(_ label: String, _ value: String) -> some View {
        (Text("\(label) ").foregroundColor(Theme.textSecondary) + Text(value).foregroundColor(Theme.textPrimary))
            .font(Theme.sans(ThemeTokens.typeValue, .regular, relativeTo: .body))
            .fixedSize(horizontal: false, vertical: true)
    }

    private var regularGaugeRow: some View {
        let layout = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading, spacing: 16)) : AnyLayout(HStackLayout(alignment: .center, spacing: 24))
        return layout {
            ThemeGauge(value: summary.socPct ?? 0, limit: charging || plugged ? summary.chargeTargetPct : nil, live: charging && isLive, tone: tone, width: gaugeWidth) {
                HStack(alignment: .firstTextBaseline, spacing: 2) {
                    Text(summary.socPct.map { "\(Int($0.rounded()))" } ?? "–")
                        .themeText(.hero, color: critical ? Theme.critical : (offline || summary.socPct == nil) ? Theme.textTertiary : nil)
                    Text("%").themeText(.value, color: Theme.textSecondary)
                }
            }
            VStack(alignment: .leading, spacing: 12) {
                if charging || plugged, let target = summary.chargeTargetPct {
                    figure("Charge limit", "\(Int(target.rounded()))", "%")
                }
                if driving, let kph = summary.speedKph {
                    let speed = NowFormat.usesMetric ? kph : kph / 1.609344
                    figure("Speed", NumberText.fixed(speed, 0), NowFormat.usesMetric ? "km/h" : "mph")
                }
                if let km = summary.rangeKm {
                    let range = NowFormat.usesMetric ? km : km / 1.609344
                    figure("Range", NumberText.fixed(range, 0), NowFormat.usesMetric ? "km" : "mi")
                }
            }
        }
    }

    private func figure(_ label: String, _ value: String, _ unit: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).themeText(.label)
            HStack(alignment: .firstTextBaseline, spacing: 4) {
                Text(value).themeText(.title)
                Text(unit).themeText(.value, color: Theme.textSecondary)
            }
        }
    }

    // MARK: Charging readout

    /// The truck's own time left when it is valid and plausible, else ours (ChargeETA); the readout says which.
    private var timeLeft: String? {
        guard let e = summary.chargeEta else { return nil }
        return e.source == .truck ? Self.plainEta(minutes: e.minutes) : "\(Self.eta(minutes: e.minutes)) · est."
    }

    @ViewBuilder
    private var detailRows: some View {
        VStack(alignment: .leading, spacing: 8) {
            if charging { chargingRows }
            if driving { drivingRows }
            if !v2, let temp = summary.outsideTempC {
                readout("Outside", NowComfort.wholeDegrees(celsius: temp))
            }
            if !v2, let cabin = summary.liveComfort?.cabinValue {
                readout("Cabin", cabin)
            }
            if let install = summary.liveInstall {
                Text(install.nowLine).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            }
            if let comfort = summary.liveComfort, !comfort.lineText.isEmpty {
                Text(comfort.lineText).themeText(.subline, color: Theme.textSecondary).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    /// The trip so far and its efficiency, from the live drive, once there is enough of it to mean something.
    @ViewBuilder
    private var drivingRows: some View {
        if let d = liveDrive, d.distanceMi > 0 {
            readout("Trip so far", NowFormat.distance(mi: d.distanceMi))
            if d.distanceMi >= 1, d.energyUsedKwh > 0, d.miPerKwh > 0 {
                readout("Efficiency", NowFormat.efficiency(miPerKwh: d.miPerKwh))
            }
        }
    }

    @ViewBuilder
    private var chargingRows: some View {
        VStack(alignment: .leading, spacing: 8) {
            if !v2, let kw = summary.chargePowerKw { readout("Power", "\(NumberText.fixed(kw, kw < 10 ? 1 : 0)) kW") }
            if !v2, let t = timeLeft, !typeSize.isAccessibilitySize { readout("Time left", t) }
            if let added = summary.chargeAddedPct, let pack = summary.packKwh, added > 0 {
                readout("Added", "\(NowFormat.oneDecimal(added / 100 * pack)) kWh", estimated: true)
            }
            if let cost = ChargingDetail.make(summary: summary, session: session, charge: charge)?.cost {
                readout("Cost so far", NowFormat.costText(cost))
            }
        }
    }

    private func readout(_ label: String, _ value: String, estimated: Bool = false) -> some View {
        let layout = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading, spacing: 2)) : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        return layout {
            Text(label).themeText(.value, color: Theme.textSecondary)
            if !typeSize.isAccessibilitySize { Spacer(minLength: 0) }
            (Text(value) + Text(estimated ? " est." : "").font(Theme.sans(ThemeTokens.typeCaption, .regular, relativeTo: .caption)).foregroundColor(Theme.textTertiary))
                .themeText(.value, color: Theme.textPrimary).multilineTextAlignment(typeSize.isAccessibilitySize ? .leading : .trailing)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(estimated ? "\(label), estimated \(value)" : "\(label), \(value)")
    }

    // MARK: Footer

    private var footer: String { Self.footer(for: summary, clock: clock) }

    /// The card as sentences for VoiceOver: units and symbols as words.
    var spoken: String {
        var parts = ["\(vehicle.name). \(SpokenText.words(Self.headline(for: summary, place: place)))."]
        if let soc = summary.socPct {
            parts.append("Charge level \(Int(soc.rounded())) percent" + (charging ? summary.chargeTargetPct.map { ", charge limit \(Int($0.rounded())) percent." } ?? "." : "."))
        }
        if let km = summary.rangeKm {
            parts.append("Range \(NowFormat.distance(mi: km / 1.609344, spoken: true)).")
        }
        let slot = self.slot
        if driving, slot == nil, let kph = summary.speedKph { parts.append("Speed \(NowFormat.speed(mph: kph / 1.609344, spoken: true)).") }
        if charging, slot == nil {
            if let kw = summary.chargePowerKw { parts.append("\(NowFormat.oneDecimal(kw)) kilowatts.") }
            if let e = summary.chargeEta {
                parts.append(e.source == .truck ? "\(ChartMath.spokenMinutes(Double(e.minutes))) left." : "About \(ChartMath.spokenMinutes(Double(e.minutes))) left, an estimate.")
            }
            if let added = summary.chargeAddedPct, let pack = summary.packKwh, added > 0 {
                parts.append("About \(NowFormat.oneDecimal(added / 100 * pack)) kilowatt hours added.")
            }
            if let cost = ChargingDetail.make(summary: summary, session: session, charge: charge)?.cost {
                parts.append("Cost so far, \(NowFormat.spokenCost(cost)).")
            }
        }
        if driving, slot == nil, let d = liveDrive, d.distanceMi > 0 {
            parts.append("Trip so far, \(NowFormat.distance(mi: d.distanceMi, spoken: true)).")
            if d.distanceMi >= 1, d.energyUsedKwh > 0, d.miPerKwh > 0 { parts.append("\(NowFormat.efficiency(miPerKwh: d.miPerKwh, spoken: true)).") }
        }
        // The slot's own words, from the figures it shows; the parked slot's weather replaces the outside temperature.
        if let slot { parts.append(slot.spoken); if parkedNoMap, let place = slot.place { parts.append("\(SpokenText.words(place)).") } }
        if soft { parts.append(graphModel?.spoken ?? "Collecting this charge's first minutes.") }
        if let temp = summary.outsideTempC, !(slot?.isParked ?? false) {
            parts.append("\(NowComfort.wholeDegrees(celsius: temp, spoken: true)) outside.")
        }
        if let install = summary.liveInstall { parts.append(install.nowLine + ".") }
        if let comfort = summary.liveComfort { parts.append(comfort.spokenText + ".") }
        parts.append(SpokenText.words(footer) + ".")
        return parts.joined(separator: " ")
    }

    // MARK: Pill and wording

    /// The age decides, as on the web's hero; a truck that needs its account reconnected keeps that as the footer line.
    /// Live while the data is current to within two minutes, Asleep while a sleeping truck's rare frames are expected,
    /// otherwise how long ago it was last seen (amber once it is older than the truck's usual cadence).
    static func pill(for summary: NowSummary, clock: Date) -> (text: String, tone: ThemePill.Tone) {
        if summary.presence == .offline { return ("Offline", .neutral) }
        if summary.freshness == .paused { return ("Paused", .neutral) }
        guard let age = summary.ageSec else { return ("No data", .neutral) }
        if summary.presence == .live, summary.kind == .asleep || (summary.kind == .plugged && summary.sleeping) { return ("Asleep", .neutral) }
        if summary.presence == .live, age <= 120 { return ("Live", .live) }
        return ("Last seen \(NowFormat.ago(age))", summary.presence == .stale ? .stale : .neutral)
    }

    /// The warnings under the hero, at most two: a low battery, a truck that keeps waking, a low tire.
    static func alerts(for s: NowSummary, vehicleName: String) -> [NowAlert] {
        var out: [NowAlert] = []
        if isCritical(s), let soc = s.socPct {
            out.append(NowAlert(id: "critical-soc", tone: .rose, text: "Battery at \(Int(soc.rounded()))%. Plan a charge soon."))
        }
        if let n = s.failedSleeps6h, n >= 3 {
            out.append(NowAlert(id: "waking", tone: .amber, text: "\(vehicleName) woke up \(n) times in the last 6 hours."))
        }
        if let bar = s.tireMinBar, bar > 0, bar < 2.2 {
            out.append(NowAlert(id: "tire", tone: .amber, text: "Lowest tire \(NumberText.fixed(bar, 2)) bar."))
        }
        return Array(out.prefix(2))
    }

    /// Under 10% and still in touch (an offline truck's last level isn't a warning).
    static func isCritical(_ s: NowSummary) -> Bool {
        guard let soc = s.socPct, soc > 0, soc < 10 else { return false }
        return s.presence != .offline
    }

    /// What the truck is doing, in the web's words.
    static func headline(for s: NowSummary, place: String? = nil) -> String {
        if s.presence == .offline { return "Not heard from recently" }
        switch s.kind {
        case .driving: return "Driving"
        case .charging:
            if (s.chargePowerKw ?? 0) <= 0.3 { return "Starting to charge…" }
            if max(s.chargePeakKw ?? 0, s.chargePowerKw ?? 0) >= 50 { return "Fast charging" }
            return place == "Home" ? "Charging at home" : "Charging"
        case .plugged:
            if let soc = s.socPct, let limit = s.chargeTargetPct, soc >= limit - 1.5 { return "Plugged in, holding \(Int(limit.rounded()))%" }
            return "Plugged in"
        case .asleep: return "Asleep"
        case .parked: return "Parked"
        case .unknown: return s.stateLabel
        }
    }

    /// How fresh it is, since when it has been in this state and how the level moved over it.
    static func footer(for s: NowSummary, clock: Date) -> String {
        switch s.freshness {
        case .needsReconnect: return "Reconnect your Rivian account on the web to see live data."
        case .paused: return "Recording is paused for this truck."
        case .fresh, .stale, .unknown:
            guard let seen = s.lastSeen, let age = s.ageSec else { return "No data yet" }
            if s.presence == .offline {
                return "Last contact \(seen.formatted(date: .omitted, time: .shortened)) (\(NowFormat.ago(age).replacingOccurrences(of: " ago", with: "")) ago)"
            }
            var parts = [s.kind == .asleep ? "Asleep · updated \(NowFormat.ago(age))" : "Updated \(NowFormat.ago(age))"]
            let stateful = [.parked, .plugged, .asleep].contains(s.kind)
            if stateful, let since = s.since {
                var text = "since \(since.formatted(date: .omitted, time: .shortened))"
                if let d = s.socChangeSinceState, abs(d) >= 0.5 { text += " (\(d > 0 ? "+" : "−")\(Int(abs(d).rounded()))%)" }
                parts.append(text)
            }
            return parts.joined(separator: " · ")
        }
    }

    /// "~42 min", "~5 h 6 m": a time to the charge limit, never more precise than the estimate.
    /// The truck's own figure, as the Rivian app shows it: no tilde and no "est.".
    static func plainEta(minutes: Int) -> String {
        if minutes < 60 { return "\(max(1, minutes)) min" }
        let h = minutes / 60, m = minutes % 60
        return m == 0 ? "\(h) h" : "\(h) h \(m) m"
    }

    static func eta(minutes: Int) -> String {
        if minutes < 60 { return "~\(max(1, minutes)) min" }
        let h = minutes / 60, m = minutes % 60
        return m == 0 ? "~\(h) h" : "~\(h) h \(m) m"
    }

    /// The status in two lines, so a long one never leaves a time orphaned on
    /// the next line: what the truck is doing (and its power), then the charge
    /// limit and since when.
    struct StatusText: Equatable {
        let headline: String
        let detail: String?
    }

    static func status(for summary: NowSummary) -> StatusText {
        var head = [summary.stateLabel]
        if let kw = summary.chargePowerKw { head.append("\(NumberText.fixed(kw, 1)) kW") }
        var detail: [String] = []
        if let target = summary.chargeTargetPct, summary.stateLabel == "Charging" {
            detail.append("to \(Int(target.rounded()))%")
        }
        if let since = summary.since {
            detail.append("since \(since.formatted(date: .omitted, time: .shortened))")
        }
        return StatusText(headline: head.joined(separator: " · "), detail: detail.isEmpty ? nil : detail.joined(separator: " · "))
    }

    /// "+22% this charge", with the peak only when it is clearly above the
    /// current power (a peak of 11.2 next to 11.1 kW is noise).
    static func chargeLine(added: Double, peakKw: Double?, powerKw: Double?) -> String {
        var s = "+\(Int(added.rounded()))% this charge"
        if let peak = peakKw, peak > (powerKw ?? 0) * 1.1 { s += " · peak \(NumberText.fixed(peak, 1)) kW" }
        return s
    }
}

struct NowAlert: Equatable, Identifiable {
    enum Tone { case rose, amber }
    let id: String
    let tone: Tone
    let text: String
}

/// A warning under the hero, rose for the battery and amber for the rest, in the web's tones.
struct NowAlertBanner: View {
    let alert: NowAlert

    private var edge: Color { alert.tone == .rose ? Theme.criticalBorder : Theme.estimateFill }
    private var ink: Color { alert.tone == .rose ? Theme.critical : Theme.estimate }

    var body: some View {
        Text(alert.text)
            .themeText(.value, color: ink)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 4 * Theme.unit).padding(.vertical, 3 * Theme.unit)
            .background(edge.opacity(0.08), in: RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: Theme.radiusInner, style: .continuous).strokeBorder(edge.opacity(0.5), lineWidth: 1))
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(alert.text)
    }
}

/// When the truck has said nothing yet: what is happening and that the last known values will appear. The month's
/// figures under it still show.
struct NoDataCard: View {
    let vehicleName: String

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Rivolt can't reach \(vehicleName) right now.").themeText(.value, color: Theme.textPrimary)
            Text("Reconnecting. The last known values appear here when available.").themeText(.subline)
        }
        .themeCard(padding: 5 * Theme.unit)
        .accessibilityElement(children: .combine)
    }
}
