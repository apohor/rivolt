import Foundation
import Observation

/// The planner's Radar button: whether the server has radar at all, whether the person turned it on, and the newest frame. The radar is NOAA/NWS
/// base reflectivity through the server's own proxy; it is live (the past couple of hours), not a forecast. A server without radar (404) or with its
/// feed down (503) simply has no button.
@MainActor
@Observable
final class RadarModel {
    enum Availability: Equatable { case unknown, available, unavailable }

    private(set) var availability = Availability.unknown
    private(set) var isOn = false
    private(set) var frame: RadarFrame?
    private var minZoom = 3
    private var maxZoom = 9
    /// The signed-out demo: its own tiles and frame, from the keys the config advertises for it.
    private var demo = false

    /// How often the newest frame is asked for while the radar is on (the frames come about every ten minutes).
    var refreshEvery: Duration = .seconds(180)

    /// Asks the server's config once (per session and server) whether it has radar mounted: only then is there a button. Anything but an answer that
    /// says so means no button and no error.
    func probe(source: some RadarSource, demo: Bool = false) async {
        guard availability == .unknown else { return }
        do {
            let config = try await source.mapsConfig()
            guard demo ? config.hasDemoRadar : config.hasRadar else { availability = .unavailable; return }
            self.demo = demo
            minZoom = (demo ? config.tiles?.radarDemoMinzoom : config.tiles?.radarMinzoom) ?? (demo ? 4 : 3)
            maxZoom = (demo ? config.tiles?.radarDemoMaxzoom : config.tiles?.radarMaxzoom) ?? (demo ? 7 : 9)
            availability = .available
        } catch {
            availability = .unavailable
        }
    }

    private func newestFrame(_ source: some RadarSource) async throws -> RadarFrame {
        demo ? try await source.demoRadarFrame() : try await source.radarFrame()
    }

    /// The button: off to on asks for the newest frame (a feed that is down means no layer and no button, quietly); on to off just turns it off.
    func toggle(source: some RadarSource) async {
        guard availability == .available else { return }
        if isOn { isOn = false; return }
        do {
            frame = try await newestFrame(source)
            isOn = true
        } catch APIError.server(let status, _, _) where status == 404 || status == 503 {
            availability = .unavailable
        } catch {
            // A blip: nothing turned on; the button is still there to tap again.
        }
    }

    private var defaultApplied = false

    /// The Radar default from the Trip planner settings: on for a person who set it, applied once per session when the server has radar (so a person who then
    /// turns it off on the map is not switched back on at the next plan). Off, or no radar here, changes nothing.
    func applyDefault(on: Bool, source: some RadarSource, demo: Bool = false) async {
        guard !defaultApplied else { return }
        await probe(source: source, demo: demo)
        guard availability == .available else { return }
        defaultApplied = true
        if on, !isOn { await toggle(source: source) }
    }

    /// Another account or server: forget it all.
    func reset() {
        defaultApplied = false
        availability = .unknown
        isOn = false
        frame = nil
        demo = false
    }

    /// While the radar is on, a newer frame is fetched every few minutes; a feed that goes down takes the layer away quietly.
    func keepFresh(source: some RadarSource) async {
        while isOn, !Task.isCancelled {
            try? await Task.sleep(for: refreshEvery)
            if Task.isCancelled || !isOn { return }
            do {
                frame = try await newestFrame(source)
            } catch APIError.server(let status, _, _) where status == 404 || status == 503 {
                isOn = false
                availability = .unavailable
                return
            } catch {
                // A blip on the way: the frame on show stays.
            }
        }
    }

    /// The layer for the map: nil when the button is off (or there is no frame yet).
    func layer(server: URL) -> RadarLayer? {
        guard isOn, availability == .available, let frame else { return nil }
        return RadarLayer(server: server, frameUnix: frame.frameUnix, minZoom: minZoom, maxZoom: maxZoom, demo: demo)
    }
}

enum RadarLogic {
    static let kindLine = "Live radar, not a forecast."
    /// A frame older than this (the server's own limit) is shown with its time and "not current", never as if it were now.
    static let staleAfter: TimeInterval = 30 * 60

    /// The strip's words over the gradient, the longest first: where the line does not fit, "moderate" is the first to go, never a wrap.
    static let legendWords = [["light", "moderate", "heavy"], ["light", "heavy"]]

    /// The frame's time ("6:42 PM"), in the zone of the phone.
    static func time(unix: Int, zone: TimeZone = .current, locale: Locale = .current) -> String {
        let f = DateFormatter()
        f.locale = locale
        f.timeZone = zone
        f.dateStyle = .none
        f.timeStyle = .short
        return f.string(from: Date(timeIntervalSince1970: TimeInterval(unix)))
    }

    static func isStale(unix: Int, now: Date = Date()) -> Bool { now.timeIntervalSince1970 - TimeInterval(unix) > staleAfter }

    /// "NOAA/NWS · 6:42 PM": the credit and the frame's time, at the end of the strip (and "· not current" for an old frame).
    static func asOf(unix: Int, now: Date = Date(), zone: TimeZone = .current, locale: Locale = .current) -> String {
        "NOAA/NWS · \(time(unix: unix, zone: zone, locale: locale))" + (isStale(unix: unix, now: now) ? " · not current" : "")
    }

    /// What VoiceOver reads for the strip: "light, moderate, heavy, NOAA/NWS radar, 6:42 PM".
    static func spoken(unix: Int, now: Date = Date(), zone: TimeZone = .current, locale: Locale = .current) -> String {
        "light, moderate, heavy, NOAA/NWS radar, \(time(unix: unix, zone: zone, locale: locale))" + (isStale(unix: unix, now: now) ? ", not current" : "") + ". \(kindLine)"
    }
}
