import Foundation

/// App Store screenshots (`-rivolt-store-shot <name>` as a launch argument, debug builds only): the app opens the demo truck on
/// the screen asked for, with the real server's sample data, so the shots are of the real screens. In a release build there is
/// no such argument: `name` is always nil.
enum StoreShots {
    /// now, money, drive, charge, plan or truck.
    static var name: String? {
        #if DEBUG
        UserDefaults.standard.string(forKey: "rivolt-store-shot")
        #else
        nil
        #endif
    }

    /// The tab to start on.
    static var tab: String {
        switch name {
        case "money": return "money"
        case "drive", "charge": return "activity"
        case "plan": return "plan"
        case "truck": return "truck"
        default: return "now"
        }
    }

    /// The Activity row to open: "drive" or "charge".
    static var open: String? { name == "drive" || name == "charge" ? name : nil }

    /// The sample trip the Plan shot opens: Seattle to Portland, where the radar has rain on the route in winter (the demo radar covers the sample
    /// routes only; the shot is of the day's real frame), else the first one with a charging stop on the way, else the first.
    static func planTrip(_ presets: [DemoTripPreset]) -> DemoTripPreset? {
        presets.first { $0.id == "seattle-portland" } ?? presets.first { ($0.summary?.chargeStops ?? 0) > 0 } ?? presets.first
    }

    /// The charge the charge shot opens, the biggest (most energy added) of the first group that has one: billed by Rivian; a
    /// labelled estimate (a network's typical price); priced some other way; any.
    static func charge(_ charges: [ActivityCharge]) -> ActivityCharge? {
        let priced = charges.filter { ActivityLogic.costLine($0).tone != .missing }
        let groups = [priced.filter { $0.costSourceEffective == "rivian" && ActivityLogic.costLine($0).tone == .billed },
                      priced.filter { ActivityLogic.costLine($0).tone == .estimate }, priced, charges]
        return groups.first { !$0.isEmpty }?.max { $0.energyAddedKwh < $1.energyAddedKwh }
    }
}
