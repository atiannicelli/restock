import Foundation
import HarborHelperShared

public enum HelperError: Error, Equatable, LocalizedError {
    case commandFailed(String, CommandOutput)
    case fullDiskAccessRequired(String)
    case invalidMountPoint(String)
    case notMounted(String)
    case notLocal(String)
    case readOnly(String)
    case unsupportedFileSystem(String, String)
    case symlink(String)
    case notDirectory(String)
    case serviceUserMissing
    case noFreeID
    case harbordMissing(String)
    case unsupportedSetting(String)
    case notRoot
    case untrustedPackage(String, String)

    public var errorDescription: String? {
        switch self {
        case .commandFailed(let command, let output):
            let detail = output.stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return "\(command) failed with status \(output.status)" + (detail.isEmpty ? "." : ": \(detail)")
        case .fullDiskAccessRequired(let path):
            return "macOS won't let Snug Harbor write to \(path) until Snug Harbor has Full Disk Access. Add Snug Harbor in System Settings › Privacy & Security › Full Disk Access, then try again."
        case .invalidMountPoint(let path):
            return "\(path) isn't a drive Snug Harbor can use. Pick / or a drive under /Volumes."
        case .notMounted(let path):
            return "No drive is mounted at \(path). Connect it and try again."
        case .notLocal(let path):
            return "\(path) is a network drive. Snug Harbor needs a drive connected to this Mac."
        case .readOnly(let path):
            return "\(path) is read-only."
        case .unsupportedFileSystem(let path, let fs):
            return "\(path) is formatted as \(fs). Erase it as APFS to use it for Snug Harbor."
        case .symlink(let path):
            return "\(path) is a symbolic link; Snug Harbor won't change ownership through it."
        case .notDirectory(let path):
            return "\(path) exists but isn't a folder."
        case .serviceUserMissing:
            return "The _harbor service account doesn't exist yet. Install the background service first."
        case .noFreeID:
            return "No free user and group ID between 400 and 499 for the _harbor service account."
        case .harbordMissing(let path):
            return "harbord isn't at \(path)."
        case .unsupportedSetting(let setting):
            return "harbor-helper can't apply \(setting)."
        case .untrustedPackage(let path, let why):
            return "Snug Harbor won't install \(path): \(why)."
        case .notRoot:
            return "Run this as root (with sudo), or add --dry-run to see the commands."
        }
    }

    /// The message harbor-helper sends the app: the description, with a code in front when the failure has a setting
    /// the app can point the user at. The helper's log and its command-line output show the plain message.
    public var wireMessage: String {
        if case .fullDiskAccessRequired = self { return HelperFailureCode.fullDiskAccess + localizedDescription }
        return localizedDescription
    }
}
