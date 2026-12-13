import SwiftUI

/// One drive or charge: tiles like the web's detail page, over our own map: a drive's route (DriveRouteMap) or where
/// a charge happened (ChargeLocationMap), each fetched when shown and kept in memory only. The back link and the title sit under the same
/// top bar as every screen.
struct ActivityDetailView: View {
    let item: ActivityItem
    var calendar: Calendar = .current

    @Environment(\.dismiss) private var dismiss
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(AppState.self) private var state
    @Environment(\.tabActive) private var tabActive
    @Environment(\.scenePhase) private var scenePhase
    /// A drive's row and samples, read once for its route map and timeline.
    @State private var driveDetail = DriveDetailModel()
    /// A charge's row, read once for its map and its session card.
    @State private var chargeRow = ChargeRowModel()
    @State private var sharing: ActivityDrive?
    /// The trimmed route for the share sheet's map, kept with the drive it belongs to (this screen is reused across drives).
    @State private var postcard: (id: String, segments: [String])?
    /// The moment the timeline's cursor is on (drag or a moment button): the route map shows where the truck was, with the readout.
    @State private var scrub: Date?

    private var scrubReadout: String? {
        guard let scrub, let data = driveDetail.timeline else { return nil }
        return DriveTimelineCard.readout(data, at: scrub, calendar: calendar, metric: NowFormat.usesMetric)
    }

    private var title: String {
        switch item {
        case .drive(let d): return (d.roundTripLegs ?? 0) > 1 ? "Round trip" : "Drive"
        case .charge(let c): return ActivityLogic.chargeTitle(c)
        }
    }

    private var tiles: [KpiTile] {
        switch item {
        case .drive(let d):
            var out = ActivityLogic.tiles(d, metric: NowFormat.usesMetric)
            // The web's "Regen recovered", once the samples are in: after Energy.
            if let regen = driveDetail.timeline?.regenTile {
                out.insert(regen, at: (out.firstIndex { $0.id == "energy" }).map { $0 + 1 } ?? out.count)
            }
            return out
        case .charge(let c): return ActivityLogic.tiles(c)
        }
    }

    /// "Trailer: none" or "Trailer: yes (not in efficiency)" (trailer_inline).
    static func trailerLine(_ d: ActivityDrive) -> String { d.hasTrailer ? "Trailer: yes (not in efficiency)" : "Trailer: none" }

    private var when: String {
        var f = Date.FormatStyle(timeZone: calendar.timeZone).weekday(.wide).month(.wide).day().hour().minute()
        f.calendar = calendar
        return item.startedAt.formatted(f)
    }

    var body: some View {
        ScrollViewReader { proxy in
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                Text(when).themeText(.subline)
                if case .drive(let d) = item {
                    if state.designPreview.contains("trailer_inline") {
                        // One line, not a sentence; the app only reads it (the correction is web only), and a merged round trip has none.
                        if (d.roundTripLegs ?? 1) <= 1 {
                            Text(Self.trailerLine(d)).themeText(.subline, color: Theme.textTertiary)
                        }
                    } else if d.hasTrailer {
                        Text("Trailer connected. This drive is left out of the efficiency figures.").themeText(.subline, color: Theme.textTertiary)
                    }
                }
                if case .drive = item { DriveRouteMap(phase: driveDetail.phase, legs: driveDetail.legs, cursor: scrub, cursorReadout: scrubReadout) }
                if case .charge(let c) = item { ChargeLocationMap(chargeID: c.id, startedAt: c.startedAt, vehicleID: c.vehicleId, row: chargeRow.phase, calendar: calendar) }
                let columns = typeSize.isAccessibilitySize
                    ? [GridItem(.flexible())]
                    : [GridItem(.flexible(), spacing: 12, alignment: .top), GridItem(.flexible(), spacing: 12, alignment: .top)]
                LazyVGrid(columns: columns, spacing: 12) {
                    ForEach(tiles) { KpiTileView(tile: $0) }
                }
                .id("tiles")
                if case .drive(let d) = item, let legs = d.legs, legs.count > 1 { RoundTripLegsCard(legs: legs, calendar: calendar) }
                if case .drive(let d) = item {
                    DriveTimelineCard(drive: d, phase: driveDetail.phase, data: driveDetail.timeline, calendar: calendar, onCursor: { scrub = $0 })
                }
                if case .charge(let c) = item { ChargeDetailSections(charge: c, row: chargeRow.phase.row, calendar: calendar) }
            }
            .padding(.horizontal, 4 * Theme.unit).padding(.vertical, 4 * Theme.unit)
        }
        .task {
            // App Store screenshots only: bring the cost tiles and the charge curve to the top once the page has loaded.
            guard StoreShots.name == "charge" else { return }
            try? await Task.sleep(nanoseconds: 20_000_000_000)
            proxy.scrollTo("tiles", anchor: .top)
        }
        }
        .background(ThemePageBackground().ignoresSafeArea())
        // Rating moment: a completed drive's summary, after a few seconds of looking (`ReviewPrompt`: once per version, never mid-drive).
        .task(id: "\(item.id)|\(tabActive)|\(scenePhase == .active)") {
            guard case .drive(let d) = item, tabActive, scenePhase == .active else { return }
            await ReviewPrompt.ask(.driveSummary, ready: ReviewPrompt.driveIsComplete(endedAt: d.endedAt) && tabActive, isDemo: state.isDemo)
        }
        .task(id: item.id) {
            if case .drive(let d) = item { await driveDetail.load(source: state.client, drive: d) }
            if case .charge(let c) = item { await chargeRow.load(source: state.client, id: c.id) }
        }
        .toolbar(.hidden, for: .navigationBar)
        .sheet(item: $sharing) { d in
            let segments = postcard?.id == d.id ? postcard?.segments ?? [] : []
            ShareCardSheet(fileName: MoneyShareCard.fileName(kind: "trip", date: d.startedAt, calendar: calendar),
                           costHint: (d.estimatedCost ?? 0) > 0 ? "Adds the estimated charging cost." : nil,
                           mapHint: segments.isEmpty ? nil : "Adds a map of the area you drove through, without place names. The start and end are cut off, and so is the area around your saved home.") { cost, map in
                MoneyShareCard.trip(d, includeCost: cost, routeSegments: map ? segments : [], calendar: calendar)
            }
            .followsAppearance()
            .task(id: d.id) { await loadPostcard(for: d) }
        }
        .safeAreaInset(edge: .top, spacing: 0) {
            VStack(spacing: 0) {
                ThemeTopBar { AccountMenu(vehicleID: nil, onRefresh: nil) }
                // One row when the title and both actions fit on it; at the largest text sizes the title takes its own line (it wraps
                // between words, never inside one) and Share and the back link sit under it.
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .center) {
                        headerTitle.fixedSize(horizontal: true, vertical: false)
                        Spacer(minLength: 8)
                        headerActions
                    }
                    VStack(alignment: .leading, spacing: 2 * Theme.unit) {
                        headerTitle.frame(maxWidth: .infinity, alignment: .leading)
                        HStack { headerActions }.frame(maxWidth: .infinity, alignment: .trailing)
                    }
                }
                .padding(.horizontal, 4 * Theme.unit).padding(.vertical, 2 * Theme.unit)
                .background(Theme.background)
                .overlay(alignment: .bottom) { Rectangle().fill(Theme.border).frame(height: 1) }
            }
        }
    }

    private var headerTitle: some View {
        Text(title).themeText(.hero).accessibilityAddTraits(.isHeader)
    }

    @ViewBuilder private var headerActions: some View {
        if case .drive(let d) = item {
            Button("Share") { sharing = d }
                .font(Theme.sans(ThemeTokens.typeValue, .regular, relativeTo: .body))
                .foregroundStyle(Theme.textBody)
                .accessibilityLabel("Share this trip")
        }
        Button { dismiss() } label: {
            Label(backLabel, systemImage: "arrow.left").font(Theme.sans(ThemeTokens.typeValue, .regular, relativeTo: .body))
        }
        .foregroundStyle(Theme.textBody)
    }

    private var backLabel: String {
        switch item {
        case .drive: return "all drives"
        case .charge: return "all charges"
        }
    }

    /// The share sheet's map (design-preview key `share_map`): fetched when the sheet opens. A drive with no usable route, or a
    /// failed call, simply has no toggle.
    private func loadPostcard(for d: ActivityDrive) async {
        postcard = nil
        guard state.designPreview.contains("share_map") else { return }
        guard let p = try? await state.client.drivePostcard(id: d.id), !p.route.segments.isEmpty else { return }
        postcard = (d.id, p.route.segments)
    }
}
