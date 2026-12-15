import AppKit
import SwiftUI

/// The licences of the software bundled in SnugHarbor.app, from Resources/THIRD_PARTY_NOTICES.txt.
@MainActor
public enum ThirdPartyNotices {
    private static var window: NSWindow?

    /// The notices text, or a pointer to the repository copy when running outside an app bundle.
    public static func text(bundle: Bundle = .main) -> String {
        if let url = bundle.url(forResource: "THIRD_PARTY_NOTICES", withExtension: "txt"),
           let text = try? String(contentsOf: url, encoding: .utf8) {
            return text
        }
        return "This development build has no bundled notices. See THIRD_PARTY_NOTICES.txt in the Snug Harbor repository."
    }

    public static func show() {
        let window = window ?? {
            let window = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: 760, height: 600),
                styleMask: [.titled, .closable, .miniaturizable, .resizable],
                backing: .buffered,
                defer: false
            )
            window.title = "Third-Party Notices"
            window.isReleasedWhenClosed = false
            window.contentView = textView(text())
            window.center()
            return window
        }()
        self.window = window
        NSApp.activate()
        window.makeKeyAndOrderFront(nil)
    }

    private static func textView(_ text: String) -> NSView {
        let scroll = NSTextView.scrollableTextView()
        if let view = scroll.documentView as? NSTextView {
            view.isEditable = false
            view.font = .monospacedSystemFont(ofSize: NSFont.smallSystemFontSize, weight: .regular)
            view.textContainerInset = NSSize(width: 12, height: 12)
            view.string = text
        }
        return scroll
    }
}
