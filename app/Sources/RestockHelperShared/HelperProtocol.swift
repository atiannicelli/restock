import Foundation

/// The XPC interface `restock-helper` vends to Restock.app. Each reply's string is nil on success and an error message
/// otherwise.
@objc public protocol RestockHelperProtocol {
    func getVersion(withReply reply: @escaping @Sendable (String) -> Void)
    /// Creates the `_restock` user and group and the Restock state and log folders.
    func prepareService(withReply reply: @escaping @Sendable (String?) -> Void)
    /// Creates `Restock/` on the volume mounted at `path`, owned by `_restock`, with ownership turned on and
    /// `staging/` kept out of Spotlight and Time Machine.
    func prepareVolume(atPath path: String, withReply reply: @escaping @Sendable (String?) -> Void)
    /// Applies one of the readiness settings, by `ReadinessSetting` raw value.
    func applySetting(_ setting: String, withReply reply: @escaping @Sendable (String?) -> Void)
    /// Installs Apple's `container` runtime from the installer package at `path`, after checking its hash against the
    /// releases Restock has tested and its signature against Apple's.
    func installContainerRuntime(atPath path: String, withReply reply: @escaping @Sendable (String?) -> Void)
}

/// Codes restock-helper puts in front of a failure message when the app can offer the setting that fixes it. The app
/// strips the code before showing the message; everything after it is what the user reads.
public enum HelperFailureCode {
    /// macOS blocked a write to a drive until Restock has Full Disk Access.
    public static let fullDiskAccess = "full-disk-access: "
}

public enum HelperIdentity {
    public static let machServiceName = "io.github.atiannicelli.restock.helper"
    public static let helperIdentifier = "io.github.atiannicelli.restock.helper"
    public static let appIdentifier = "io.github.atiannicelli.restock"
    public static let plistName = "io.github.atiannicelli.restock.helper.plist"
    public static let logSubsystem = "io.github.atiannicelli.restock.helper"

    public static func interface() -> NSXPCInterface {
        NSXPCInterface(with: RestockHelperProtocol.self)
    }
}

/// The readiness settings the helper applies, named as in the admin API's `fix_action`.
public enum ReadinessSetting: String, CaseIterable, Sendable {
    case autorestart
    case noSleep = "no_sleep"
    case automount
    case upsHalt = "ups_halt"
    case firewallAllow = "firewall_allow"
}

/// Code signing requirements each side holds the other to.
public enum CodeRequirement {
    /// What the helper accepts as Restock.app: the Developer ID team when the helper has one, otherwise (ad-hoc local
    /// builds) the exact app bundle the helper ships in.
    public static func app(teamID: String?, adhocCDHash: String?) -> String? {
        if let teamID, !teamID.isEmpty {
            return developerID(identifier: HelperIdentity.appIdentifier, teamID: teamID)
        }
        guard let adhocCDHash, !adhocCDHash.isEmpty else { return nil }
        return "identifier \"\(HelperIdentity.appIdentifier)\" and cdhash H\"\(adhocCDHash)\""
    }

    /// What the app accepts as `restock-helper`.
    public static func helper(teamID: String?) -> String {
        if let teamID, !teamID.isEmpty {
            return developerID(identifier: HelperIdentity.helperIdentifier, teamID: teamID)
        }
        return "identifier \"\(HelperIdentity.helperIdentifier)\""
    }

    static func developerID(identifier: String, teamID: String) -> String {
        "anchor apple generic and identifier \"\(identifier)\" and certificate leaf[subject.OU] = \"\(teamID)\""
    }
}
