import MapLibre
import SwiftUI

/// One drive's route on the map, as the web draws it: the recorded trace snapped to roads through our own Valhalla,
/// coloured by speed (mph buckets) over a faint glow, routed gaps solid and unknown ones dashed, with start and end
/// pins and a speed legend, over our basemap. The recorded line shows at once and is replaced when the snapped one
/// arrives; without samples it's the stored route, without that the ends. The drive and its samples come from the
/// screen (DriveDetailModel, shared with the timeline), held in memory while it is open. No location services.
struct DriveRouteMap: View {
    let phase: DriveDetailModel.Phase
    /// A merged round trip's legs, each with its own route and samples: all of them are drawn, with a pin for each stop.
    var legs: [DriveDetailModel.Leg] = []
    /// The timeline's cursor: a dot where the truck was at that moment, and its readout in a chip (the web's map cursor).
    var cursor: Date?
    var cursorReadout: String?

    @Environment(AppState.self) private var state
    @Environment(\.colorScheme) private var scheme
    @State private var drawing: RouteSnap.Drawing?
    @State private var failed = false
    @State private var empty = false
    /// The nothing-to-draw drive was one whose truck sent no usable live location (the server says so).
    @State private var noLocation = false
    /// How the basemap is doing once the drive's route arrived.
    @State private var health = MapHealth.ok
    /// The route's layers are on the map (the speed legend shows only over a drawn speed route).
    @State private var routeDrawn = false
    /// The pins' positions in the map once it has fitted the route (for the Start and End pills), with the map's size.
    @State private var pins = RouteMapView.Pins()
    /// The measured frames of the legend card, the credit and the expand mark (the pills keep clear of them; the camera fits above them).
    @State private var obstacles: [CGRect]?
    /// What the line is coloured by (the web's legend switch); the first the drive supports until a person picks.
    @State private var picked: RouteGradient.Metric?

    private var metric: RouteGradient.Metric {
        guard let drawing else { return .speed }
        let available = drawing.availableMetrics
        return picked.flatMap { available.contains($0) ? $0 : nil } ?? available.first ?? .speed
    }

    var body: some View {
        // The map, and under it the legend card (the switch, the range, the two times): the map stays clean and the route gets its whole height.
        VStack(spacing: 8) {
            mapCard
            if let drawing {
                RouteLegendCard(drawing: drawing, ready: routeDrawn && health == .ok, metric: metric, metrics: drawing.availableMetrics,
                                selection: Binding(get: { metric }, set: { picked = $0 }), times: pillTimes)
            }
        }
        .task(id: phase) { await load() }
    }

    private var mapCard: some View {
        ZStack {
            if empty {
                MapMessage(text: noLocation ? DriveRouteMap.noLocationText : "No route was recorded for this drive.")
            } else if let drawing, !failed, health != .failed, let style = MapStyle.json(dark: scheme == .dark, server: state.mapServer) {
                // A picture of the route, not a map to explore: it never takes the detail screen's scrolling.
                RouteMapView(styleJSON: style, drawing: drawing, onHealth: { health = $0 }, onDrawn: { routeDrawn = true }, onPins: { pins = $0 }, metric: metric, gapDim: state.designPreview.contains("gap_dim"), cursor: cursorCoord,
                             bottomInset: RouteMapView.bottomInset(obstacles: obstacles, mapHeight: pins.size.height))
                    .allowsHitTesting(false)
                    .accessibilityElement()
                    .accessibilityLabel("Map of the drive route")
                    .routeDecor(drawing: drawing, ready: routeDrawn && health == .ok, pins: pins, times: pillTimes, metric: metric, showsExpand: openable, obstacles: $obstacles)
                    .overlay(alignment: .topLeading) {
                        if let cursorReadout, cursorCoord != nil {
                            // The timeline below says it aloud; this is the sighted reader's.
                            Text(cursorReadout).mapCaption().foregroundStyle(Theme.textPrimary).lineLimit(1).fixedSize()
                                .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
                                .padding(.horizontal, 6).padding(.vertical, 3)
                                .background(Theme.background.opacity(0.85), in: RoundedRectangle(cornerRadius: 6))
                                .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Theme.border, lineWidth: 1))
                                .padding(6)
                                .accessibilityHidden(true)
                        }
                    }
                    .overlay { if health == .noTiles { MapUnavailableOverlay() } }
            } else if failed || health == .failed || drawing != nil {
                // The drive or the basemap couldn't load, or the bundled style is missing: never an endless spinner.
                MapMessage(text: "Map unavailable.")
            } else {
                ProgressView()
            }
        }
        .frame(maxWidth: .infinity)
        .frame(height: 250)
        .background(Theme.card)
        .clipShape(RoundedRectangle(cornerRadius: Theme.radiusCard, style: .continuous))
        .overlay(RoundedRectangle(cornerRadius: Theme.radiusCard, style: .continuous).strokeBorder(Theme.border, lineWidth: 1))
        .opensFullScreenMap(enabled: openable, mark: false, title: "Drive route", recenterLabel: "Recenter on the route") { recenter in
            if let drawing, let style = MapStyle.json(dark: scheme == .dark, server: state.mapServer) {
                DriveRouteFullMap(styleJSON: style, drawing: drawing, times: pillTimes, recenter: recenter, initial: metric)
            }
        }
    }

    /// Where the dot goes: the samples' fix at the cursor's moment.
    private var cursorCoord: RouteSnap.Coord? {
        guard let cursor, case .loaded(_, let samples?) = phase else { return nil }
        return RouteSnap.cursorCoord(at: cursor, samples: samples)
    }

    /// The inline map is drawn and the basemap is up: it can open full screen.
    private var openable: Bool { drawing != nil && routeDrawn && health == .ok && !empty && !failed }

    /// "9:15 PM" and "11:28 PM": the drive's own start and end, in the phone's time zone and clock style (the web's pills do the same).
    private var pillTimes: (start: String?, end: String?)? {
        guard case .loaded(let d, _) = phase else { return nil }
        func f(_ date: Date?) -> String? { date?.formatted(date: .omitted, time: .shortened) }
        if legs.count > 1 { return (f(legs.first?.route.startedAt ?? legs.first?.leg.startedAt), f(legs.last?.route.endedAt ?? legs.last?.leg.endedAt)) }
        return (f(d.startedAt), f(d.endedAt))
    }

    private func load() async {
        MapNetwork.prepare(server: state.mapServer, token: state.mapToken)
        health = .ok
        routeDrawn = false
        let client = state.client
        let drive: DriveRoute, samples: [DriveSample]?
        switch phase {
        case .loading:
            return
        case .failed:
            failed = true
            return
        case .loaded(let d, let s):
            drive = d
            samples = s
            failed = false
        }
        if legs.count > 1 {
            await loadLegs(client: client)
            return
        }
        // The drive's samples (and 10 minutes either side, for the parked pins), as the web's detail page.
        if let samples, let path = RouteSnap.path(drive: drive, samples: samples) {
            drawing = RouteSnap.raw(path)
            if let snapped = await RouteSnap.snap(path, source: client), !Task.isCancelled { drawing = snapped }
            return
        }
        // No samples: the stored route (no speeds), else nothing to draw.
        let stored = drive.points
        if stored.count >= 2 {
            drawing = RouteSnap.Drawing(pieces: [RouteSnap.Piece(coords: stored, speed: nil)], routedGaps: [], gaps: [],
                                        start: stored.first, end: stored.last, hasSpeed: false)
        } else {
            noLocation = drive.locationUnavailable == true
            empty = true
        }
    }

    /// A round trip: each leg's own line (its samples, snapped), joined, with a "Parked N min" label where the truck stopped.
    private func loadLegs(client: some RouteSnapSource) async {
        let paths: [(Int, RouteSnap.Path)] = legs.enumerated().compactMap { i, l in
            l.samples.flatMap { RouteSnap.path(drive: l.route, samples: $0) }.map { (i, $0) }
        }
        // A leg with no samples falls back to its stored route, so no leg goes missing.
        func stored(_ l: DriveDetailModel.Leg) -> RouteSnap.Drawing? {
            l.route.points.count >= 2
                ? RouteSnap.Drawing(pieces: [RouteSnap.Piece(coords: l.route.points, speed: nil)], routedGaps: [], gaps: [],
                                    start: l.route.points.first, end: l.route.points.last, hasSpeed: false)
                : nil
        }
        func tags(_ ds: [RouteSnap.Drawing?]) -> [RouteSnap.Drawing.LegTag] {
            legs.enumerated().compactMap { i, l in
                guard let m = l.leg.parkedMinAfter, ds.indices.contains(i), let end = ds[i]?.end ?? ds[i]?.pieces.last?.coords.last else { return nil }
                return RouteSnap.Drawing.LegTag(coord: end, text: "Parked \(RouteSnap.parkedText(minutes: m))")
            }
        }
        func join(_ ds: [RouteSnap.Drawing?]) -> RouteSnap.Drawing? {
            guard var d = RouteSnap.merge(ds.compactMap { $0 }) else { return nil }
            d.legTags = tags(ds)
            return d
        }
        var current: [RouteSnap.Drawing?] = legs.indices.map { i in paths.first { $0.0 == i }.map { RouteSnap.raw($0.1) } ?? stored(legs[i]) }
        guard let raw = join(current) else {
            noLocation = legs.allSatisfy { $0.route.locationUnavailable == true }
            empty = true
            return
        }
        drawing = raw
        var snappedAny = false
        for (i, path) in paths {
            if let snapped = await RouteSnap.snap(path, source: client), !Task.isCancelled { current[i] = snapped; snappedAny = true }
        }
        if snappedAny, !Task.isCancelled, let d = join(current) { drawing = d }
    }

    /// What the server observed, with no cause and no fault.
    static let noLocationText = "The vehicle didn't report its location during this drive."
}

/// The legend, the credit and the Start/End pills over a route map (inline or full screen). `ready`: the route's layers are on a working basemap.
private struct RouteDecor: ViewModifier {
    let drawing: RouteSnap.Drawing
    let ready: Bool
    let pins: RouteMapView.Pins
    let times: (start: String?, end: String?)?
    var clipPins = false
    var metric = RouteGradient.Metric.speed
    var metrics: [RouteGradient.Metric] = []
    var selection: Binding<RouteGradient.Metric>?

    /// The expand mark in the corner (the inline map opens full screen on a tap); not on the full-screen map itself.
    var showsExpand = false
    /// The frames of what sits on the map, as drawn (the legend card with its switch, the credit, the expand mark), in the map's own space:
    /// the Start and End pills keep clear of exactly these, at any text size.
    @Binding var obstacles: [CGRect]?

    func body(content: Content) -> some View {
        content
            .overlay(alignment: .bottomTrailing) { MapAttribution().measured() }
            .overlay(alignment: .topTrailing) {
                if showsExpand { ExpandMark().measured() }
            }
            .overlay {
                if ready, pins.size.width > 0, let times {
                    // A pin panned out of the map takes its pill with it.
                    let bounds = CGRect(origin: .zero, size: pins.size)
                    PinPillsOverlay(size: pins.size, start: pins.start.flatMap { clipPins && !bounds.contains($0) ? nil : $0 },
                                    end: pins.end.flatMap { clipPins && !bounds.contains($0) ? nil : $0 },
                                    startTime: times.start, endTime: times.end,
                                    legend: false,
                                    obstacles: obstacles, startLine: pins.startLine, endLine: pins.endLine)
                }
            }
            // The named space is declared outside the overlays: they are measured in it, so it must contain them.
            .coordinateSpace(name: MapObstacles.space)
            .onPreferenceChange(MapObstacles.Key.self) { frames in
                // A few points of air around each, so a pill never touches a card; only a real change re-places the pills.
                let padded = frames.map { $0.insetBy(dx: -4, dy: -4) }
                if padded != obstacles { obstacles = padded }
            }
    }
}

/// The frames of the things drawn over a map, measured where they are (never assumed): each reports its rectangle in the map's coordinate space.
enum MapObstacles {
    static let space = "routeMap"

    struct Key: PreferenceKey {
        static let defaultValue: [CGRect] = []
        static func reduce(value: inout [CGRect], nextValue: () -> [CGRect]) { value += nextValue() }
    }
}

extension View {
    /// Reports this view's frame in the map's space as something the pills must avoid.
    func measured() -> some View {
        background(GeometryReader { g in Color.clear.preference(key: MapObstacles.Key.self, value: [g.frame(in: .named(MapObstacles.space))]) })
    }
}

/// The small mark that says the inline map opens full screen.
struct ExpandMark: View {
    var body: some View {
        Image(systemName: "arrow.up.left.and.arrow.down.right")
            .font(.system(size: 12, weight: .semibold))
            .foregroundStyle(Theme.textSecondary)
            .frame(width: 28, height: 28)
            .background(Theme.background.opacity(0.8), in: Circle())
            .padding(6)
            .accessibilityHidden(true)
            .allowsHitTesting(false)
    }
}

extension View {
    fileprivate func routeDecor(drawing: RouteSnap.Drawing, ready: Bool, pins: RouteMapView.Pins, times: (start: String?, end: String?)?, clipPins: Bool = false,
                                metric: RouteGradient.Metric = .speed, selection: Binding<RouteGradient.Metric>? = nil, showsExpand: Bool = false,
                                obstacles: Binding<[CGRect]?>) -> some View {
        modifier(RouteDecor(drawing: drawing, ready: ready, pins: pins, times: times, clipPins: clipPins, metric: metric,
                            metrics: drawing.availableMetrics, selection: selection, showsExpand: showsExpand, obstacles: obstacles))
    }
}

/// The drive's route full screen: the same drawing, gradient, pins, pills and legend, to pinch, pan and double-tap zoom.
struct DriveRouteFullMap: View {
    let styleJSON: String
    let drawing: RouteSnap.Drawing
    let times: (start: String?, end: String?)?
    let recenter: Int
    /// The colour mode the inline map was showing.
    var initial = RouteGradient.Metric.speed
    @State private var picked: RouteGradient.Metric?
    @Environment(AppState.self) private var state: AppState?
    @State private var health = MapHealth.ok
    @State private var routeDrawn = false
    @State private var pins = RouteMapView.Pins()
    @State private var obstacles: [CGRect]?

    private var metric: RouteGradient.Metric {
        let available = drawing.availableMetrics
        let want = picked ?? initial
        return available.contains(want) ? want : (available.first ?? .speed)
    }

    var body: some View {
        VStack(spacing: 8) {
            RouteMapView(styleJSON: styleJSON, drawing: drawing, onHealth: { health = $0 }, onDrawn: { routeDrawn = true }, onPins: { pins = $0 },
                         interactive: true, recenter: recenter, metric: metric, gapDim: state?.designPreview.contains("gap_dim") == true,
                         bottomInset: RouteMapView.bottomInset(obstacles: obstacles, mapHeight: pins.size.height))
                .accessibilityElement()
                .accessibilityLabel("Map of the drive route, full screen")
                .accessibilityHint("Pinch to zoom, drag to move")
                .routeDecor(drawing: drawing, ready: routeDrawn && health == .ok, pins: pins, times: times, clipPins: true, metric: metric, obstacles: $obstacles)
                .overlay { if health == .noTiles { MapUnavailableOverlay() } }
            RouteLegendCard(drawing: drawing, ready: routeDrawn && health == .ok, metric: metric, metrics: drawing.availableMetrics,
                            selection: Binding(get: { metric }, set: { picked = $0 }), times: times)
                .padding(.horizontal, 12).padding(.bottom, 8)
        }
    }
}

/// The speed legend as a small corner card, laid out like the web's: a title line that carries the unit ("Speed, mph"), then a bar of the
/// bands this drive uses with each band's lower bound under its own segment. A column is as wide as its label, so ticks never collide or
/// wrap whatever the text size (it follows Dynamic Type up to a point: past that the map card would run out of room).
struct SpeedLegend: View {
    let bands: [RouteSnap.Speed]
    static let title = "Speed, mph"

    var body: some View {
        if !bands.isEmpty {
            VStack(alignment: .leading, spacing: 2) {
                Text(Self.title).foregroundStyle(Theme.textTertiary).lineLimit(1).fixedSize()
                // Six points between columns and a 24 pt minimum: "50" and "65+" stay apart at the largest size this legend follows.
                HStack(spacing: 6) {
                    ForEach(bands, id: \.rawValue) { b in
                        VStack(spacing: 1) {
                            RoundedRectangle(cornerRadius: 1.5).fill(RouteMapView.color(b)).frame(height: 3)
                            Text(b.shortLabel).lineLimit(1).fixedSize()
                        }
                        .frame(minWidth: 24)
                    }
                }
            }
            .mapCaption()
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .foregroundStyle(Theme.textBody)
            // Its own width (the bars are flexible shapes and would otherwise take the whole map).
            .fixedSize()
            .padding(.horizontal, 6).padding(.vertical, 4)
            .background(Theme.background.opacity(0.78), in: RoundedRectangle(cornerRadius: 6))
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Theme.border, lineWidth: 1))
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("Route coloured by speed in miles per hour: \(bands.map(\.label).joined(separator: ", "))")
        }
    }
}

/// The legend of the smooth gradient: the title, a bar in the ramp's colours, and the two ends of the drive's own scale ("32 mph" and "55 mph",
/// in the account's units), as the web's legend card.
struct GradientLegend: View {
    let lo: Double
    let hi: Double
    var metric: RouteGradient.Metric = .speed
    /// The colour modes the drive supports, and the one shown: the switch appears when there is more than one.
    var metrics: [RouteGradient.Metric] = []
    var selection: Binding<RouteGradient.Metric>?
    @Environment(\.colorScheme) private var scheme

    static let title = "Speed"
    static func title(_ m: RouteGradient.Metric) -> String {
        switch m {
        case .speed: return "Speed"
        case .efficiency: return "Efficiency (est.)"
        case .elevation: return "Elevation"
        }
    }

    /// What the colours mean, said in full for VoiceOver (efficiency is worked out from the battery, not Rivian's own figure).
    static func spoken(_ m: RouteGradient.Metric) -> String {
        switch m {
        case .speed: return "speed"
        case .efficiency: return "efficiency, estimated from the battery's change"
        case .elevation: return "elevation"
        }
    }

    private var unit: RouteGradient.DistanceUnit { DisplayUnits.distanceMetric ? .kilometres : .miles }
    var labels: (min: String, max: String) { RouteGradient.legend(lo: lo, hi: hi, metric: metric, unit: unit) }

    /// "Speed 12–64 mph": the two ends share the unit.
    var line: String {
        let l = labels
        guard let space = l.max.firstIndex(of: " ") else { return "\(Self.title(metric)) \(l.min)–\(l.max)" }
        let unitText = String(l.max[l.max.index(after: space)...])
        let minNumber = l.min.split(separator: " ").first.map(String.init) ?? l.min
        return "\(Self.title(metric)) \(minNumber)–\(l.max[..<space]) \(unitText)"
    }

    var body: some View {
        let traits = UITraitCollection(userInterfaceStyle: scheme == .dark ? .dark : .light)
        // One line, "Speed 12–64 mph", over a bar as wide as the line; a switch above it when the drive has more than one colour mode.
        VStack(alignment: .leading, spacing: 3) {
            if metrics.count > 1, let selection {
                MetricSwitch(metrics: metrics, selection: selection)
            }
            Text(line).lineLimit(1).fixedSize()
            RoundedRectangle(cornerRadius: 1.5)
                .fill(LinearGradient(gradient: RouteRamp.ramp(metric).gradient(traits: traits), startPoint: .leading, endPoint: .trailing))
                .frame(height: 3)
        }
        .mapCaption()
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .foregroundStyle(Theme.textBody)
        .fixedSize()
        .padding(.horizontal, 6).padding(.vertical, 4)
        .background(Theme.background.opacity(0.78), in: RoundedRectangle(cornerRadius: 6))
        .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Theme.border, lineWidth: 1))
        .accessibilityElement(children: metrics.count > 1 ? .contain : .ignore)
        .accessibilityLabel("Route coloured by \(Self.spoken(metric)), from \(labels.min) to \(labels.max)")
    }
}

/// "Speed | Efficiency | Elevation": the route's colour modes, as the web's legend switch.
struct MetricSwitch: View {
    let metrics: [RouteGradient.Metric]
    @Binding var selection: RouteGradient.Metric

    static func label(_ m: RouteGradient.Metric) -> String {
        switch m {
        case .speed: return "Speed"
        case .efficiency: return "Efficiency"
        case .elevation: return "Elevation"
        }
    }

    var body: some View {
        HStack(spacing: 2) {
            ForEach(metrics, id: \.self) { m in
                Button { selection = m } label: {
                    Text(Self.label(m)).lineLimit(1).fixedSize()
                        .fontWeight(.medium)
                        .padding(.horizontal, 6).padding(.vertical, 3)
                        .foregroundStyle(m == selection ? Theme.textPrimary : Theme.textSecondary)
                        .background(m == selection ? Theme.borderStrong : Color.clear, in: RoundedRectangle(cornerRadius: 5))
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Colour by \(Self.label(m).lowercased())")
                .accessibilityAddTraits(m == selection ? .isSelected : [])
            }
        }
    }
}

/// MapLibre's view of a drawing: a glow, the line in speed buckets, routed and unknown gaps, and the pins. The
/// sources are updated in place when the snapped drawing replaces the recorded one.
struct RouteMapView: UIViewRepresentable {
    let styleJSON: String
    let drawing: RouteSnap.Drawing
    var onHealth: (MapHealth) -> Void = { _ in }
    /// The route's layers went onto the map.
    var onDrawn: () -> Void = {}
    /// The pins' positions in the map (and its size) each time the camera is fitted: where the Start and End pills go. Unused by the plan map.
    var onPins: ((Pins) -> Void)?

    struct Pins: Equatable {
        var size: CGSize = .zero
        var start: CGPoint?
        var end: CGPoint?
        /// The route's first stretch from each pin, in map points (about 100 pt of it): a pill never lies along it.
        var startLine: [CGPoint] = []
        var endLine: [CGPoint] = []
    }
    /// A map to explore (pinch, pan, double-tap zoom; never rotate or tilt), as on the full-screen screen.
    var interactive = false
    /// Bump to put the camera back on the whole route (the full-screen map's recenter button).
    var recenter = 0
    /// A radar frame under the route (the planner's Radar button), nil for none.
    var radar: RadarLayer?
    /// What the gradient is coloured by.
    var metric: RouteGradient.Metric = .speed
    /// gap_dim (design preview): dropouts solid and faded in the route's own colour, not dashed grey.
    var gapDim = false
    /// Where the timeline's cursor is: a dot over the route (nil: none).
    var cursor: RouteSnap.Coord?
    /// The cursor is the planner's truck at the forecast's hour: a bigger dot with a green ring, so it is the one dot to look for.
    var cursorIsTruck = false
    /// Space at the bottom the camera keeps clear for what is drawn over the map there (the legend card and the credit), from their measured
    /// frames: the route and its pins fit above them, never under.
    var bottomInset: CGFloat = 0
    /// The same at the top (the planner's layer chips): the route, its pins and its labels fit below it.
    var topInset: CGFloat = 0
    /// The frames of what is drawn over the map (the chips, the status line, the buttons), in its space: a pin's label keeps clear of them.
    var overlayFrames: [CGRect] = []

    /// The bottom inset for `obstacles` (frames in the map's space) on a map `mapHeight` tall: the tallest of those in the lower half, plus air.
    static func bottomInset(obstacles: [CGRect]?, mapHeight: CGFloat) -> CGFloat {
        guard let obstacles, mapHeight > 0 else { return 0 }
        let low = obstacles.filter { $0.midY > mapHeight / 2 }.map { mapHeight - $0.minY }
        return (low.max() ?? 0) + 8
    }
    /// A tap on a charging stop's pin (its index in `drawing.stops`).
    var onStop: ((Int) -> Void)?
    /// A tap on a leg's weather label (its index in `drawing.legTags`).
    var onLegTag: ((Int) -> Void)?
    /// A tap that hit no pin or label: the place under the finger and how many metres a thumb's width covers there, for the planner's "tap the route".
    var onTapAt: ((RouteSnap.Coord, Double) -> Void)?
    /// A long press on the map (the place under the finger): the planner's "drop a pin here". Only on a map that can be explored.
    var onLongPress: ((RouteSnap.Coord) -> Void)?
    /// The middle of the map each time it moves (the planner's "move a stop" mode, where the stop follows the crosshair).
    var onCenter: ((RouteSnap.Coord) -> Void)?
    /// The weather labels the map actually drew (not those it left out, or could not draw), each time it comes to rest: for the UI tests.
    var onDrawnLegTags: (([DrawnLabel]) -> Void)?

    struct DrawnLabel: Equatable {
        var point: CGPoint
        var text: String
    }

    static let sourceID = "rivolt-route"

    /// A speed bucket's colour (nil: the plain line).
    static func color(_ b: RouteSnap.Speed?) -> Color {
        switch b {
        case .under5?: return Theme.routeSpeedUnder5
        case .to25?: return Theme.routeSpeed5to25
        case .to50?: return Theme.routeSpeed25to50
        case .to65?: return Theme.routeSpeed50to65
        case .over65?: return Theme.routeSpeed65Plus
        case nil: return Theme.routeLine
        }
    }

    func makeCoordinator() -> Coordinator { Coordinator(drawing: drawing, onHealth: onHealth, onDrawn: onDrawn, onPins: onPins) }

    func makeUIView(context: Context) -> MLNMapView {
        let map = MLNMapView.displayOnly(styleJSON: styleJSON, watch: context.coordinator, interactive: interactive)
        context.coordinator.interactive = interactive
        // The fit's margins are the map's content inset (`fitCamera`); left to itself MapLibre would reset it from the safe area.
        map.automaticallyAdjustsContentInset = false
        if interactive { context.coordinator.onCamera = { [weak c = context.coordinator] m in c?.cameraMoved(m) } }
        if onStop != nil || onLegTag != nil || onTapAt != nil {
            map.addGestureRecognizer(UITapGestureRecognizer(target: context.coordinator, action: #selector(Coordinator.tapped(_:))))
        }
        if interactive, onLongPress != nil {
            let press = UILongPressGestureRecognizer(target: context.coordinator, action: #selector(Coordinator.pressed(_:)))
            press.minimumPressDuration = 0.5
            map.addGestureRecognizer(press)
        }
        return map
    }

    func updateUIView(_ map: MLNMapView, context: Context) {
        context.coordinator.onStop = onStop
        context.coordinator.onLegTag = onLegTag
        context.coordinator.onTapAt = onTapAt
        context.coordinator.onLongPress = onLongPress
        context.coordinator.onCenter = onCenter
        context.coordinator.onDrawnLegTags = onDrawnLegTags
        context.coordinator.gapDim = gapDim
        context.coordinator.setStyle(styleJSON, on: map)
        context.coordinator.cursorIsTruck = cursorIsTruck
        context.coordinator.setCursor(cursor)
        context.coordinator.setBottomInset(bottomInset, on: map)
        context.coordinator.setTopInset(topInset, on: map)
        context.coordinator.setOverlays(overlayFrames, on: map)
        context.coordinator.setMetric(metric, on: map)
        context.coordinator.update(drawing, on: map)
        context.coordinator.setRadar(radar, on: map)
        context.coordinator.recenter(recenter, on: map)
    }

    final class Coordinator: MapLoadWatch {
        private var drawing: RouteSnap.Drawing
        private var radar: RadarLayer?
        private var sources: [String: MLNShapeSource] = [:]
        private let onDrawn: () -> Void
        private let onPins: ((Pins) -> Void)?
        var onStop: ((Int) -> Void)?
        var onLegTag: ((Int) -> Void)?
        var onTapAt: ((RouteSnap.Coord, Double) -> Void)?
        var onLongPress: ((RouteSnap.Coord) -> Void)?
        var onCenter: ((RouteSnap.Coord) -> Void)?
        var onDrawnLegTags: (([DrawnLabel]) -> Void)?

        init(drawing: RouteSnap.Drawing, onHealth: @escaping (MapHealth) -> Void, onDrawn: @escaping () -> Void = {}, onPins: ((Pins) -> Void)? = nil) {
            self.drawing = drawing
            self.onDrawn = onDrawn
            self.onPins = onPins
            super.init(onHealth: onHealth)
        }

        private static func line(_ coords: [RouteSnap.Coord], attributes: [String: Any] = [:]) -> MLNPolylineFeature {
            var c = coords.map { CLLocationCoordinate2D(latitude: $0.lat, longitude: $0.lon) }
            let f = MLNPolylineFeature(coordinates: &c, count: UInt(c.count))
            f.attributes = attributes
            return f
        }

        /// The features of each source for a drawing.
        private static func shapes(_ d: RouteSnap.Drawing) -> [String: MLNShape] {
            let pieces = d.pieces.map { line($0.coords, attributes: ["b": $0.speed?.rawValue ?? -1]) }
            let pins: [MLNPointFeature] = [(d.start, "start"), (d.end, "end")].compactMap { c, kind in
                guard let c else { return nil }
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: c.lat, longitude: c.lon)
                f.attributes = ["kind": kind]
                return f
            }
            let stops: [MLNPointFeature] = d.stops.enumerated().map { i, s in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: s.coord.lat, longitude: s.coord.lon)
                f.attributes = ["i": i, "label": MapGlyphs.drawable(s.label), "a": "bottom"]
                return f
            }
            let along: [MLNPointFeature] = d.along.enumerated().map { i, s in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: s.coord.lat, longitude: s.coord.lon)
                f.attributes = ["i": i, "label": MapGlyphs.drawable(s.label), "p": s.emphasis ? 1 : 0, "k": s.kind]
                return f
            }
            let legTags: [MLNPointFeature] = d.legTags.enumerated().map { i, t in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: t.coord.lat, longitude: t.coord.lon)
                f.attributes = ["i": i, "t": MapGlyphs.drawable(t.text), "a": "left"]
                return f
            }
            // The picked pin again on its own, so it can be drawn over the rest: a stop, or past the stops a charger along the route.
            let focus: [MLNPointFeature] = d.focus.flatMap { i -> MLNPointFeature? in
                if d.stops.indices.contains(i) { return stops[i] }
                let j = i - d.stops.count
                return along.indices.contains(j) ? along[j] : nil
            }.map { [$0] } ?? []
            return [
                "stops": MLNShapeCollectionFeature(shapes: stops),
                "legtags": MLNShapeCollectionFeature(shapes: legTags),
                "along": MLNShapeCollectionFeature(shapes: along),
                "focus": MLNShapeCollectionFeature(shapes: focus.map { f in
                    let copy = MLNPointFeature()
                    copy.coordinate = f.coordinate
                    return copy
                }),
                "pieces": MLNShapeCollectionFeature(shapes: pieces),
                "preview": MLNShapeCollectionFeature(shapes: (d.preview.map { $0.count >= 2 ? [line($0)] : [] } ?? [])),
                "routed": MLNShapeCollectionFeature(shapes: d.routedGaps.map { line($0) }),
                "gaps": MLNShapeCollectionFeature(shapes: d.gaps.map { line([$0.from, $0.to]) }),
                "pins": MLNShapeCollectionFeature(shapes: pins),
            ]
        }

        override func styleLoaded(_ map: MLNMapView, _ style: MLNStyle) {
            MapLoadWatch.clear(style, prefix: RouteMapView.sourceID)
            sources = [:]
            legTagSides = []
            stopAnchors = []
            for (name, shape) in Self.shapes(drawing) {
                let s = MLNShapeSource(identifier: "\(RouteMapView.sourceID)-\(name)", shape: shape, options: nil)
                style.addSource(s)
                sources[name] = s
            }
            func lineLayer(_ id: String, _ source: String, color: Color, width: Double, opacity: Double) -> MLNLineStyleLayer {
                let l = MLNLineStyleLayer(identifier: "\(RouteMapView.sourceID)-\(id)", source: sources[source]!)
                l.lineColor = NSExpression(forConstantValue: UIColor(color))
                l.lineWidth = NSExpression(forConstantValue: width)
                l.lineOpacity = NSExpression(forConstantValue: opacity)
                l.lineCap = NSExpression(forConstantValue: "round")
                l.lineJoin = NSExpression(forConstantValue: "round")
                return l
            }
            // The glow under everything recorded, then the gaps, then the line by speed, then the pins.
            // (On the gradient the glow is a wider, fainter copy of the gradient itself, added with it.)
            if !gradientOn { style.addLayer(lineLayer("glow", "pieces", color: Theme.routeGlow, width: 9, opacity: 0.18)) }
            style.addLayer(lineLayer("routed", "routed", color: Theme.routeGap, width: 2.5, opacity: 0.75))
            if gapDim {
                // One solid layer per dropout (a few at most), each in the colour the route has where it begins.
                let colors = drawing.gapColors(metric: metric, gradientOn: gradientOn, traits: map.traitCollection)
                let width = gradientOn ? 3.5 : 3.0
                for (i, chain) in drawing.gapChains().enumerated() {
                    var coords = chain.coords.map { CLLocationCoordinate2D(latitude: $0.lat, longitude: $0.lon) }
                    let source = MLNShapeSource(identifier: "\(RouteMapView.sourceID)-gapdim-\(i)", shape: MLNPolylineFeature(coordinates: &coords, count: UInt(coords.count)), options: nil)
                    style.addSource(source)
                    let l = MLNLineStyleLayer(identifier: "\(RouteMapView.sourceID)-gapdim-\(i)", source: source)
                    l.lineColor = NSExpression(forConstantValue: colors[chain.first])
                    l.lineWidth = NSExpression(forConstantValue: width)
                    l.lineOpacity = NSExpression(forConstantValue: RouteSnap.Drawing.gapDimOpacity)
                    l.lineCap = NSExpression(forConstantValue: "round")
                    l.lineJoin = NSExpression(forConstantValue: "round")
                    style.addLayer(l)
                }
            } else {
                let dashed = lineLayer("gaps", "gaps", color: Theme.routeGap, width: 2, opacity: 0.7)
                dashed.lineDashPattern = NSExpression(forConstantValue: [3, 3])
                dashed.lineCap = NSExpression(forConstantValue: "butt")
                style.addLayer(dashed)
            }
            // The what-if preview: the edited stretch, dashed in the accent colour over the plan's own line.
            let previewLayer = lineLayer("preview", "preview", color: Theme.accent, width: 4, opacity: 0.95)
            previewLayer.lineDashPattern = NSExpression(forConstantValue: [2, 2])
            previewLayer.lineCap = NSExpression(forConstantValue: "butt")
            style.addLayer(previewLayer)
            if gradientOn {
                addGradientRuns(drawing, map: map, style: style)
            } else {
                for b in [nil] + RouteSnap.Speed.allCases.map(Optional.some) {
                    let l = lineLayer("speed\(b?.rawValue ?? -1)", "pieces", color: RouteMapView.color(b), width: 3, opacity: 0.95)
                    l.predicate = NSPredicate(format: "b == %d", b?.rawValue ?? -1)
                    style.addLayer(l)
                }
            }
            for (kind, color) in [("start", Theme.routeStart), ("end", Theme.routeEnd)] {
                let c = MLNCircleStyleLayer(identifier: "\(RouteMapView.sourceID)-pin-\(kind)", source: sources["pins"]!)
                c.predicate = NSPredicate(format: "kind == %@", kind)
                c.circleColor = NSExpression(forConstantValue: UIColor(color))
                c.circleRadius = NSExpression(forConstantValue: 6)
                c.circleStrokeColor = NSExpression(forConstantValue: UIColor.white)
                c.circleStrokeWidth = NSExpression(forConstantValue: 2)
                style.addLayer(c)
            }
            do {
                let small = MLNCircleStyleLayer(identifier: "\(RouteMapView.sourceID)-along", source: sources["along"]!)
                // A charger is the amber pin; a hotel violet, a campground green; one of a preferred network is larger with an accent ring.
                // (a Medium, Level 2, charger is lime, as on the web)
                let hotel = UIColor(red: 0.65, green: 0.55, blue: 0.98, alpha: 1), camp = UIColor(red: 0.13, green: 0.77, blue: 0.37, alpha: 1)
                let medium = UIColor(red: 0.64, green: 0.90, blue: 0.21, alpha: 1)
                small.circleColor = NSExpression(format: "TERNARY(k == 1, %@, TERNARY(k == 2, %@, TERNARY(k == 3, %@, %@)))", hotel, camp, medium, UIColor(Theme.chargePin))
                small.circleOpacity = NSExpression(forConstantValue: 0.85)
                small.circleRadius = NSExpression(format: "TERNARY(p == 1, 8, 5)")
                small.circleStrokeColor = NSExpression(format: "TERNARY(p == 1, %@, %@)", UIColor(Theme.accent), UIColor(Theme.chargePinInk))
                small.circleStrokeWidth = NSExpression(format: "TERNARY(p == 1, 3, 1.5)")
                style.addLayer(small)
            }
            do {
                let dot = MLNCircleStyleLayer(identifier: "\(RouteMapView.sourceID)-stop", source: sources["stops"]!)
                dot.circleColor = NSExpression(forConstantValue: UIColor(Theme.chargePin))
                dot.circleRadius = NSExpression(forConstantValue: 8)
                dot.circleStrokeColor = NSExpression(forConstantValue: UIColor(Theme.chargePinInk))
                dot.circleStrokeWidth = NSExpression(forConstantValue: 2)
                style.addLayer(dot)
                // "a" is the side the label hangs from its pin (reflowStopLabels): centred, or pulled in from the map's edge so it is not cut off.
                // "v" is above the pin, or below it where the room above is under something drawn over the map (the chips, the status line, the buttons).
                for (id, v, dy) in [("stop-label", "above", -1.1), ("stop-label-below", "below", 1.1)] {
                    let text = MLNSymbolStyleLayer(identifier: "\(RouteMapView.sourceID)-\(id)", source: sources["stops"]!)
                    text.predicate = NSPredicate(format: "v == %@", v)
                    text.text = NSExpression(forKeyPath: "label")
                    text.textFontNames = NSExpression(forConstantValue: ["Noto Sans Medium"])
                    text.textFontSize = NSExpression(forConstantValue: ThemeTokens.typeMapCaption)
                    text.textColor = NSExpression(forConstantValue: UIColor(Theme.textPrimary))
                    text.textHaloColor = NSExpression(forConstantValue: UIColor(Theme.background))
                    text.textHaloWidth = NSExpression(forConstantValue: 1.5)
                    text.textAnchor = NSExpression(forKeyPath: "a")
                    text.textOffset = NSExpression(forConstantValue: NSValue(cgVector: CGVector(dx: 0, dy: dy)))
                    style.addLayer(text)
                }
                // The weather on each leg, as a label beside the line: a label that would lie over another is left out by the map itself.
                // Right of its point (`a` = left) unless the coordinator found no room there: then a second layer draws it left of the point.
                for (id, side, dx) in [("legtags", "left", 0.9), ("legtags-r", "right", -0.9)] {
                    let weather = MLNSymbolStyleLayer(identifier: "\(RouteMapView.sourceID)-\(id)", source: sources["legtags"]!)
                    weather.predicate = NSPredicate(format: "a == %@", side)
                    weather.text = NSExpression(forKeyPath: "t")
                    weather.textFontNames = NSExpression(forConstantValue: ["Noto Sans Medium"])
                    weather.textFontSize = NSExpression(forConstantValue: ThemeTokens.typeMapCaption)
                    weather.textColor = NSExpression(forConstantValue: UIColor(Theme.textPrimary))
                    weather.textHaloColor = NSExpression(forConstantValue: UIColor(Theme.background))
                    weather.textHaloWidth = NSExpression(forConstantValue: 2)
                    weather.textAnchor = NSExpression(forConstantValue: side)
                    weather.textOffset = NSExpression(forConstantValue: NSValue(cgVector: CGVector(dx: dx, dy: 0)))
                    style.addLayer(weather)
                }
                let ring = MLNCircleStyleLayer(identifier: "\(RouteMapView.sourceID)-stop-focus", source: sources["focus"]!)
                ring.circleColor = NSExpression(forConstantValue: UIColor(Theme.accent))
                ring.circleRadius = NSExpression(forConstantValue: 12)
                ring.circleStrokeColor = NSExpression(forConstantValue: UIColor.white)
                ring.circleStrokeWidth = NSExpression(forConstantValue: 3)
                style.addLayer(ring)
            }
            // The timeline's cursor dot, over the line and the stops but under the leg weather labels (a label is never hidden by the dot; 6 pt, white ring).
            let cursorSource = MLNShapeSource(identifier: "\(RouteMapView.sourceID)-cursor", shape: nil, options: nil)
            style.addSource(cursorSource)
            let dot = MLNCircleStyleLayer(identifier: "\(RouteMapView.sourceID)-cursor", source: cursorSource)
            dot.circleRadius = NSExpression(forConstantValue: 6)
            dot.circleColor = NSExpression(forConstantValue: UIColor(Theme.textPrimary))
            dot.circleStrokeColor = NSExpression(forConstantValue: UIColor(Theme.background))
            dot.circleStrokeWidth = NSExpression(forConstantValue: 2)
            if let tags = style.layer(withIdentifier: "\(RouteMapView.sourceID)-legtags") { style.insertLayer(dot, below: tags) } else { style.addLayer(dot) }
            self.cursorSource = cursorSource
            cursorLayer = dot
            setCursor(cursorAt)
            if !keepCamera { fit(map) }
            RadarLayer.apply(radar, to: style)
            DispatchQueue.main.async { self.onDrawn() }
        }

        /// The Radar button was turned on or off, or a newer frame arrived.
        func setRadar(_ r: RadarLayer?, on map: MLNMapView) {
            guard r != radar else { return }
            radar = r
            if let style = map.style { RadarLayer.apply(r, to: style) }
        }

        /// The line as a smooth gradient of speed: each unbroken run is its own source (the gradient is along one line) and layer, coloured by the
        /// speed at each vertex on the web's scale (5th to 95th percentile), under the pins.
        /// The line is a gradient: of speed when it varies enough, and of another mode once that is picked.
        private var gradientOn: Bool { metric == .speed ? drawing.usesGradient : (drawing.range(for: metric) != nil && !drawing.runs.isEmpty) }

        private func addGradientRuns(_ d: RouteSnap.Drawing, map: MLNMapView, style: MLNStyle) {
            guard let range = d.range(for: metric) else { return }
            let traits = map.traitCollection
            let below = style.layer(withIdentifier: "\(RouteMapView.sourceID)-pin-start")
            for (i, run) in d.runs.enumerated() {
                var coords = run.coords.map { CLLocationCoordinate2D(latitude: $0.lat, longitude: $0.lon) }
                let line = MLNPolylineFeature(coordinates: &coords, count: UInt(coords.count))
                let source = MLNShapeSource(identifier: "\(RouteMapView.sourceID)-run-\(i)", shape: line, options: [.lineDistanceMetrics: true])
                style.addSource(source)
                let layer = MLNLineStyleLayer(identifier: "\(RouteMapView.sourceID)-run-\(i)", source: source)
                let stops = RouteGradient.stops(progress: run.progress, values: run.filledValues(metric), lo: range.lo, hi: range.hi)
                var colours: [NSNumber: UIColor] = [:]
                for s in stops { colours[NSNumber(value: s.offset)] = RouteRamp.ramp(metric).color(at: s.t, traits: traits) }
                let gradient = NSExpression(forMLNInterpolating: NSExpression.lineProgressVariable, curveType: .linear, parameters: nil, stops: NSExpression(forConstantValue: colours))
                func style_(_ l: MLNLineStyleLayer, width: Double, opacity: Double) {
                    l.lineGradient = gradient
                    l.lineWidth = NSExpression(forConstantValue: width)
                    l.lineOpacity = NSExpression(forConstantValue: opacity)
                    l.lineCap = NSExpression(forConstantValue: "round")
                    l.lineJoin = NSExpression(forConstantValue: "round")
                }
                let look = RouteSnap.GradientStyle.of(run)
                var layers: [MLNLineStyleLayer] = []
                // The glow: the same gradient, wider and fainter, under the line (not under a stretch the router guessed).
                if let g = look.glow {
                    let glow = MLNLineStyleLayer(identifier: "\(RouteMapView.sourceID)-run-glow-\(i)", source: source)
                    style_(glow, width: g.width, opacity: g.opacity)
                    layers.append(glow)
                }
                style_(layer, width: look.width, opacity: look.opacity)
                layers.append(layer)
                for l in layers { if let below { style.insertLayer(l, below: below) } else { style.addLayer(l) } }
            }
        }

        /// A long press: where the finger is, as a place on the map (with a tap of haptic feedback).
        @objc func pressed(_ g: UILongPressGestureRecognizer) {
            guard g.state == .began, let map = g.view as? MLNMapView else { return }
            let c = map.convert(g.location(in: map), toCoordinateFrom: map)
            UIImpactFeedbackGenerator(style: .medium).impactOccurred()
            onLongPress?(RouteSnap.Coord(lat: c.latitude, lon: c.longitude))
        }

        /// The stop under a tap, if any (a generous 22 pt box, for a thumb).
        @objc func tapped(_ g: UITapGestureRecognizer) {
            guard let map = g.view as? MLNMapView else { return }
            let p = g.location(in: map)
            let box = CGRect(x: p.x - 22, y: p.y - 22, width: 44, height: 44)
            // A stop pin wins over a charger under it; a charger is numbered after the stops.
            if let i = map.visibleFeatures(in: box, styleLayerIdentifiers: ["\(RouteMapView.sourceID)-stop"]).first?.attribute(forKey: "i") as? Int {
                onStop?(i)
            } else if let j = map.visibleFeatures(in: box, styleLayerIdentifiers: ["\(RouteMapView.sourceID)-along"]).first?.attribute(forKey: "i") as? Int {
                onStop?(drawing.stops.count + j)
            } else if let k = map.visibleFeatures(in: box, styleLayerIdentifiers: Self.legTagLayers).first?.attribute(forKey: "i") as? Int {
                onLegTag?(k)
            } else if let onTapAt {
                let c = map.convert(p, toCoordinateFrom: map)
                onTapAt(RouteSnap.Coord(lat: c.latitude, lon: c.longitude), map.metersPerPoint(atLatitude: c.latitude) * 24)
            }
        }

        /// The snapped drawing replaces the recorded one in the same sources.
        func update(_ d: RouteSnap.Drawing, on map: MLNMapView) {
            guard d != drawing else { return }
            var sameButFocus = drawing
            sameButFocus.focus = d.focus
            let refit = sameButFocus != d
            let runsChanged = d.runs != drawing.runs || d.usesGradient != drawing.usesGradient
            drawing = d
            guard !sources.isEmpty else { return }
            for (name, shape) in Self.shapes(d) { sources[name]?.shape = shape }
            legTagSides = []
            stopAnchors = []
            // The snapped line replaced the recorded one: its runs (and so its gradient layers) are different ones. Start the map's layers over.
            if runsChanged, let style = map.style { styleLoaded(map, style) }
            // Picking a stop only moves the ring: the camera stays where the person left it, except that on a map that can be panned a stop
            // picked in the list is brought into view when it is not (above whatever covers the map's bottom).
            if refit { panned = false; fit(map) } else if interactive, d.focus != nil { easeToFocus(d, on: map) }
        }

        override func resized(_ map: MLNMapView) { fit(map) }

        private static let legTagLayers: Set<String> = ["\(RouteMapView.sourceID)-legtags", "\(RouteMapView.sourceID)-legtags-r"]

        /// Which side of its point each leg label is drawn on (`a` on the feature): left of the point when the room to its right is too short for the text.
        private var legTagSides: [String] = []
        private func reflowLegTags(_ map: MLNMapView) {
            let w = map.bounds.width
            guard w > 0, let source = sources["legtags"] else { return }
            // About 6.4 pt a character at the caption size, plus the 0.9 em gap and a margin.
            let sides = drawing.legTags.map { t -> String in
                let x = map.convert(CLLocationCoordinate2D(latitude: t.coord.lat, longitude: t.coord.lon), toPointTo: map).x
                let room = CGFloat(t.text.count) * 6.4 + 10 + 8
                return x + room > w && x > w / 2 ? "right" : "left"
            }
            guard sides != legTagSides, sides.count == drawing.legTags.count else { return }
            legTagSides = sides
            let tags: [MLNPointFeature] = drawing.legTags.enumerated().map { i, t in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: t.coord.lat, longitude: t.coord.lon)
                f.attributes = ["i": i, "t": MapGlyphs.drawable(t.text), "a": sides[i]]
                return f
            }
            source.shape = MLNShapeCollectionFeature(shapes: tags)
        }

        /// Frames (in the map's space) of what is drawn over it: a stop's label never lies under one.
        var overlays: [CGRect] = []
        func setOverlays(_ frames: [CGRect], on map: MLNMapView) {
            guard frames != overlays else { return }
            overlays = frames
            stopAnchors = []
            reflowStopLabels(map)
        }

        /// The anchor of each pin's label (`a` on the feature): centred over the pin, or hung from its left or right edge when the text would pass the map's edge.
        static func stopLabelAnchor(x: CGFloat, width: CGFloat, chars: Int) -> String {
            // The text wraps at MapLibre's default 10 ems (110 pt at the 11 pt caption): a long label is that wide, not 10 characters.
            let half = min(CGFloat(chars) * 6.4, 110) / 2 + 8
            if x - half < 0 { return "bottom-left" }
            if x + half > width { return "bottom-right" }
            return "bottom"
        }

        /// Where the label of the pin at (x, y) is drawn: the anchor, and whether it is above the pin or (when the room above is under one of `obstacles`
        /// and the room below is not) below it.
        static func stopLabelPlace(x: CGFloat, y: CGFloat, width: CGFloat, chars: Int, obstacles: [CGRect]) -> (anchor: String, below: Bool) {
            let above = stopLabelAnchor(x: x, width: width, chars: chars)
            let textW = min(CGFloat(chars) * 6.4, 110) + 4
            let lines = max(1, (CGFloat(chars) * 6.4 / 110).rounded(.up))
            let h = lines * 14 + 2
            let minX: CGFloat = above == "bottom-left" ? x : above == "bottom-right" ? x - textW : x - textW / 2
            func frame(_ top: CGFloat) -> CGRect { CGRect(x: minX, y: top, width: textW, height: h) }
            let up = frame(y - 14 - h)
            guard obstacles.contains(where: { $0.intersects(up) }) else { return (above, false) }
            let down = frame(y + 4)
            guard !obstacles.contains(where: { $0.intersects(down) }) else { return (above, false) }
            return (above.replacingOccurrences(of: "bottom", with: "top"), true)
        }
        private var stopAnchors: [String] = []
        private func reflowStopLabels(_ map: MLNMapView) {
            let w = map.bounds.width
            guard w > 0, let source = sources["stops"] else { return }
            let anchors = drawing.stops.map { s -> String in
                let p = map.convert(CLLocationCoordinate2D(latitude: s.coord.lat, longitude: s.coord.lon), toPointTo: map)
                return Self.stopLabelPlace(x: p.x, y: p.y, width: w, chars: s.label.count, obstacles: overlays).anchor
            }
            guard anchors != stopAnchors, anchors.count == drawing.stops.count else { return }
            stopAnchors = anchors
            let stops: [MLNPointFeature] = drawing.stops.enumerated().map { i, s in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: s.coord.lat, longitude: s.coord.lon)
                f.attributes = ["i": i, "label": MapGlyphs.drawable(s.label), "a": anchors[i], "v": anchors[i].hasPrefix("top") ? "below" : "above"]
                return f
            }
            source.shape = MLNShapeCollectionFeature(shapes: stops)
        }

        private var drawnLegTags: [DrawnLabel]?
        override func rendered(_ map: MLNMapView) {
            reflowLegTags(map)
            reflowStopLabels(map)
            guard let onDrawnLegTags else { return }
            let drawn = map.visibleFeatures(in: map.bounds, styleLayerIdentifiers: Self.legTagLayers).compactMap { f -> DrawnLabel? in
                guard let text = f.attribute(forKey: "t") as? String else { return nil }
                return DrawnLabel(point: map.convert(f.coordinate, toPointTo: map), text: text)
            }
            guard drawn != drawnLegTags else { return }
            drawnLegTags = drawn
            DispatchQueue.main.async { onDrawnLegTags(drawn) }
        }

        private var cursorSource: MLNShapeSource?
        private var cursorAt: RouteSnap.Coord?

        /// The dot for the timeline's cursor, moved in place (no layer rebuild, the camera stays).
        var cursorIsTruck = false
        private var cursorLayer: MLNCircleStyleLayer?
        func setCursor(_ c: RouteSnap.Coord?) {
            cursorAt = c
            cursorLayer?.circleRadius = NSExpression(forConstantValue: cursorIsTruck ? 10 : 6)
            cursorLayer?.circleStrokeColor = NSExpression(forConstantValue: UIColor(cursorIsTruck ? Theme.accent : Theme.background))
            cursorLayer?.circleStrokeWidth = NSExpression(forConstantValue: cursorIsTruck ? 4 : 2)
            cursorSource?.shape = c.map { c in
                let f = MLNPointFeature()
                f.coordinate = CLLocationCoordinate2D(latitude: c.lat, longitude: c.lon)
                return f
            }
        }

        var interactive = false

        /// Eases the camera to the focused pin when it is outside the part of the map that can be seen.
        private func easeToFocus(_ d: RouteSnap.Drawing, on map: MLNMapView) {
            guard let i = d.focus, map.bounds.width > 0 else { return }
            let all = d.stops + d.along
            guard all.indices.contains(i) else { return }
            let c = CLLocationCoordinate2D(latitude: all[i].coord.lat, longitude: all[i].coord.lon)
            let seen = map.bounds.inset(by: UIEdgeInsets(top: max(60, topInset + 20), left: 40, bottom: max(60, bottomInset + 20), right: 40))
            if !seen.contains(map.convert(c, toPointTo: map)) { map.setCenter(c, animated: true) }
        }

        /// Whether the person panned or zoomed since the route was last framed: a new cover (the planner's sheet settling at another height) then
        /// leaves the camera where they put it. A new route, or the recenter button, frames it again.
        private(set) var panned = false
        override func cameraWillChange(_ map: MLNMapView, byGesture: Bool) { if byGesture { panned = true } }

        private var bottomInset: CGFloat = 0
        /// The legend card was measured (or changed, as its switch row appears), or the planner's sheet settled: fit the route above it. Only ever
        /// at rest (the owner passes the settled height, never one mid-drag).
        func setBottomInset(_ inset: CGFloat, on map: MLNMapView) {
            guard abs(inset - bottomInset) >= 1 else { return }
            bottomInset = inset
            if map.bounds.height > 0, !sources.isEmpty, !panned { fit(map) }
        }

        private var topInset: CGFloat = 0
        func setTopInset(_ inset: CGFloat, on map: MLNMapView) {
            guard abs(inset - topInset) >= 1 else { return }
            topInset = inset
            if map.bounds.height > 0, !sources.isEmpty, !panned { fit(map) }
        }

        private var metric = RouteGradient.Metric.speed
        var gapDim = false
        private var keepCamera = false
        /// A colour mode was picked: the gradient layers start over in the new colours, the camera stays where it is.
        func setMetric(_ m: RouteGradient.Metric, on map: MLNMapView) {
            guard m != metric else { return }
            metric = m
            guard !sources.isEmpty, let style = map.style else { return }
            keepCamera = true
            styleLoaded(map, style)
            keepCamera = false
        }

        private var recentered = 0
        /// The recenter button was pressed: the whole route in view again, eased there.
        func recenter(_ count: Int, on map: MLNMapView) {
            guard count != recentered else { return }
            recentered = count
            panned = false
            fitCamera(map, animated: true)
        }

        /// A pan or zoom: the pins' places moved, and the pills with them.
        func cameraMoved(_ map: MLNMapView) {
            reportPins(map)
            if let onCenter {
                // The middle of the view (where the planner's crosshair is), not of the inset frame `centerCoordinate` reports.
                let c = map.convert(CGPoint(x: map.bounds.midX, y: map.bounds.midY), toCoordinateFrom: map)
                DispatchQueue.main.async { onCenter(RouteSnap.Coord(lat: c.latitude, lon: c.longitude)) }
            }
        }

        /// The camera on the whole drawing. MapLibre ignores a fit while the view has no size, so it's made again
        /// when the view gets one (`resized`).
        private func fit(_ map: MLNMapView) {
            fitCamera(map)
            reportPins(map)
        }

        /// Where the two pins are on screen, for the pills (the map is a picture, so this is the final camera).
        private func reportPins(_ map: MLNMapView) {
            guard let onPins, map.bounds.width > 0 else { return }
            func point(_ c: RouteSnap.Coord?) -> CGPoint? { c.map { map.convert(CLLocationCoordinate2D(latitude: $0.lat, longitude: $0.lon), toPointTo: map) } }
            // About 100 pt of the line from each pin, followed from the ends of the drawn line.
            func stretch(_ coords: [RouteSnap.Coord]) -> [CGPoint] {
                var out: [CGPoint] = []
                for c in coords {
                    guard let p = point(c) else { continue }
                    if let last = out.last, hypot(p.x - last.x, p.y - last.y) < 4 { continue }
                    out.append(p)
                    if let first = out.first, hypot(p.x - first.x, p.y - first.y) >= 100 { break }
                }
                return out
            }
            let first = drawing.pieces.first?.coords ?? []
            let last = drawing.pieces.last?.coords.reversed() ?? []
            let pins = Pins(size: map.bounds.size, start: point(drawing.start), end: point(drawing.end),
                            startLine: stretch(first), endLine: stretch(Array(last)))
            DispatchQueue.main.async { onPins(pins) }
        }

        private func fitCamera(_ map: MLNMapView, animated: Bool = false) {
            guard map.bounds.width > 0, map.bounds.height > 0 else { return }
            var coords = (drawing.fitTo.flatMap { $0.count >= 2 ? $0 : nil } ?? (drawing.allCoords + [drawing.start, drawing.end].compactMap { $0 }))
                .map { CLLocationCoordinate2D(latitude: $0.lat, longitude: $0.lon) }
            guard !coords.isEmpty else { return }
            let lats = coords.map(\.latitude), lons = coords.map(\.longitude)
            // One spot (a frozen fix): centred, as the web does, never a zero-size fit.
            if (lats.max()! - lats.min()!) < 1e-4 && (lons.max()! - lons.min()!) < 1e-4 {
                map.setCenter(coords[0], zoomLevel: 15, animated: animated)
                return
            }
            // The margins go in as the content inset, not as edge padding: MapLibre keeps edge padding only until the view next lays out, so a
            // fit above a sheet that settled lower would otherwise be undone at once.
            let inset = UIEdgeInsets(top: max(24, topInset), left: 24, bottom: max(32, bottomInset), right: 24)
            if map.contentInset != inset { map.setContentInset(inset, animated: false, completionHandler: nil) }
            map.setVisibleCoordinates(&coords, count: UInt(coords.count), edgePadding: .zero, animated: animated)
        }
    }
}

/// The tiles are OpenStreetMap data (ODbL): a small credit in the corner of every map, as the web's. The Protomaps
/// style and its licence are credited in Acknowledgements (owner's call, Oct 22).
struct MapAttribution: View {
    static let text = "© OpenStreetMap"

    var body: some View {
        Text(Self.text)
            .mapCaption()
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .foregroundStyle(Theme.textSecondary)
            .padding(.horizontal, 3).padding(.vertical, 1)
            .background(Theme.background.opacity(0.6), in: RoundedRectangle(cornerRadius: 3))
            .padding(4)
            .accessibilityLabel("Map data OpenStreetMap")
    }
}

extension View {
    /// The one size of text over a map (`type.mapCaption`): the speed chip, the credit, the legends and the pin labels all read the same.
    func mapCaption() -> some View {
        font(Theme.sans(ThemeTokens.typeMapCaption, .regular, relativeTo: .caption2))
    }
}

extension MLNMapView {
    /// A map that is a picture: our style (as JSON, never fetched), no user location, no pan, zoom, rotation or tilt,
    /// no compass, the credit drawn by the SwiftUI side (MapAttribution) instead of the info button, and no MapLibre
    /// mark (its BSD licence asks for the notice in Acknowledgements, not a logo). `watch` is its delegate from the
    /// start, so it sees the style even when MapLibre loads it inside the initialiser. `interactive` allows pan and
    /// pinch-zoom (never rotation or tilt), for a map that is a screen's main content (the Activity map).
    static func displayOnly(styleJSON: String, watch: MapLoadWatch, interactive: Bool = false) -> DisplayMapView {
        let map = DisplayMapView(frame: .zero, styleJSON: styleJSON)
        map.showsUserLocation = false
        map.isRotateEnabled = false
        map.isPitchEnabled = false
        map.isScrollEnabled = interactive
        map.isZoomEnabled = interactive
        map.compassView.isHidden = true
        map.attributionButton.isHidden = true
        map.logoView.isHidden = true
        watch.attach(map, styleJSON: styleJSON)
        return map
    }
}

/// A MapLibre view that says when its size changes: SwiftUI creates it at zero size and lays it out later, and a
/// camera fit made before that is ignored.
final class DisplayMapView: MLNMapView {
    var onResize: ((MLNMapView) -> Void)?
    private var laidOutSize = CGSize.zero

    override func layoutSubviews() {
        super.layoutSubviews()
        guard bounds.width > 0, bounds.height > 0, bounds.size != laidOutSize else { return }
        laidOutSize = bounds.size
        onResize?(self)
    }
}

/// "Map unavailable." over a map whose tiles haven't loaded (it goes when they do).
struct MapUnavailableOverlay: View {
    var body: some View {
        MapMessage(text: "Map unavailable.")
            .padding(.horizontal, 8).padding(.vertical, 4)
            .background(Theme.card.opacity(0.9), in: RoundedRectangle(cornerRadius: Theme.radiusInner))
    }
}

/// A quiet line in a map's place when there is nothing to draw.
struct MapMessage: View {
    let text: String
    var body: some View { Text(text).themeText(.subline, color: Theme.textTertiary) }
}

/// How a map's basemap is doing, for the line over it.
enum MapHealth: Equatable {
    case ok
    /// Every tile request so far failed: shown over the map, and cleared when a tile arrives (MapLibre retries, so a
    /// slow connection recovers on its own).
    case noTiles
    /// The map itself failed (its style or the connection): for good.
    case failed
}

/// The basemap's health from what MapLibre reports, kept apart from the delegate so it can be tested. Each event
/// returns the new health when it changed.
struct MapLoadState {
    private(set) var health = MapHealth.ok
    private var tilesLoaded = 0
    private var tileErrors = 0

    /// A tile arrived (network or cache): a "no tiles yet" line clears.
    mutating func tileLoaded() -> MapHealth? {
        tilesLoaded += 1
        return health == .noTiles ? set(.ok) : nil
    }

    /// A tile request failed. A map that never settles (a host that never answers keeps it loading; the fixtures' launch) never reaches
    /// `idle`, and would stay a blank grey card: once two requests failed and none has loaded it says so here. A tile that arrives
    /// later still clears it.
    @discardableResult
    mutating func tileFailed() -> MapHealth? {
        tileErrors += 1
        return tileErrors >= 2 && tilesLoaded == 0 ? set(.noTiles) : nil
    }

    /// The map settled: every tile so far failed and none loaded.
    mutating func idle() -> MapHealth? {
        tileErrors > 0 && tilesLoaded == 0 ? set(.noTiles) : nil
    }

    /// The map itself failed (style or connection): for good.
    mutating func mapFailed() -> MapHealth? { set(.failed) }

    private mutating func set(_ h: MapHealth) -> MapHealth? {
        guard health != .failed, h != health else { return nil }
        health = h
        return h
    }
}

/// What both maps' MapLibre delegates share: the style's arrival (`styleLoaded`), the view's size (`resized`), and
/// how the basemap is doing.
class MapLoadWatch: NSObject, MLNMapViewDelegate {
    private let onHealth: (MapHealth) -> Void
    private var state = MapLoadState()
    /// The style JSON last given to the map (compared here, not with MapLibre's `styleJSON`, which needn't echo it).
    private var styleJSON: String?

    init(onHealth: @escaping (MapHealth) -> Void) { self.onHealth = onHealth }

    /// Adds this map's sources and layers to a style that finished loading. Called again for a new style (light or
    /// dark), and possibly twice for one, so it starts by clearing its own (`clear`).
    func styleLoaded(_ map: MLNMapView, _ style: MLNStyle) {}

    /// The view got or changed its size.
    func resized(_ map: MLNMapView) {}

    /// Becomes `map`'s delegate. A style given as JSON can finish loading inside MapLibre's initialiser, before
    /// there was a delegate to tell, and nothing was ever drawn on it (0.2.6: no route, no pins, the camera on the
    /// whole world): a style already in is handled here.
    func attach(_ map: DisplayMapView, styleJSON: String) {
        self.styleJSON = styleJSON
        map.delegate = self
        map.onResize = { [weak self] in self?.resized($0) }
        if let style = map.style { styleLoaded(map, style) }
    }

    /// Switches the map to `json` when it differs from the last one given (light/dark); true when it did.
    @discardableResult
    func setStyle(_ json: String, on map: MLNMapView) -> Bool {
        guard json != styleJSON else { return false }
        styleJSON = json
        map.styleJSON = json
        return true
    }

    /// Removes the sources and layers whose identifiers start with `prefix`.
    static func clear(_ style: MLNStyle, prefix: String) {
        for layer in style.layers where layer.identifier.hasPrefix(prefix) { style.removeLayer(layer) }
        for source in style.sources where source.identifier.hasPrefix(prefix) { style.removeSource(source) }
    }

    /// The camera moved (a person panned or zoomed a full-screen map).
    var onCamera: ((MLNMapView) -> Void)?
    /// The camera is about to move, by the person's hand (a pan, a pinch, a double tap) or by the app.
    func cameraWillChange(_ map: MLNMapView, byGesture: Bool) {}
    func mapView(_ map: MLNMapView, regionWillChangeWith reason: MLNCameraChangeReason, animated: Bool) {
        cameraWillChange(map, byGesture: !reason.isDisjoint(with: [.gesturePan, .gesturePinch, .gestureZoomIn, .gestureZoomOut, .gestureOneFingerZoom, .gestureRotate, .gestureTilt]))
    }
    func mapViewRegionIsChanging(_ map: MLNMapView) { onCamera?(map) }
    func mapView(_ map: MLNMapView, regionDidChangeAnimated animated: Bool) { onCamera?(map) }

    func mapView(_ map: MLNMapView, didFinishLoading style: MLNStyle) { styleLoaded(map, style) }

    func mapViewDidFailLoadingMap(_ map: MLNMapView, withError error: Error) { report(state.mapFailed()) }

    func mapView(_ map: MLNMapView, tileDidTriggerAction operation: MLNTileOperation, x: Int, y: Int, z: Int, wrap: Int,
                 overscaledZ: Int, sourceID: String) {
        switch operation {
        case .loadFromNetwork, .loadFromCache: report(state.tileLoaded())
        case .error: report(state.tileFailed())
        default: break
        }
    }

    func mapViewDidBecomeIdle(_ map: MLNMapView) { report(state.idle()) }

    /// A frame was drawn (on the fixtures' launch, whose tiles never arrive, the map never comes to rest: this still comes).
    func mapViewDidFinishRenderingFrame(_ map: MLNMapView, fullyRendered: Bool) { rendered(map) }
    func rendered(_ map: MLNMapView) {}

    private func report(_ h: MapHealth?) {
        guard let h else { return }
        DispatchQueue.main.async { self.onHealth(h) }
    }
}
