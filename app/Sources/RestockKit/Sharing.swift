import CoreGraphics
import CoreImage
import CoreImage.CIFilterBuiltins
import Foundation
import RestockAPI

/// Addresses other devices on the network use to reach the portal.
public struct ShareAddresses: Equatable, Sendable {
    /// The Bonjour address, such as `http://restock.local`.
    public var bonjour: String?
    /// Plain IP addresses, for devices without `.local` support.
    public var ip: [String]

    public init(bonjour: String?, ip: [String]) {
        self.bonjour = bonjour
        self.ip = ip
    }

    public init(_ lan: Schemas.LanState) {
        let suffix = lan.port == 80 ? "" : ":\(lan.port)"
        let fromURLs = lan.urls.filter { Self.isIPAddressURL($0) }
        let fromInterfaces = lan.interfaces.compactMap(\.ipv4).map { "http://\($0)\(suffix)" }
        var ip: [String] = []
        for url in fromURLs + fromInterfaces where !ip.contains(where: { Self.sameAddress($0, url) }) { ip.append(url) }
        let bonjour = lan.urls.first { !Self.isIPAddressURL($0) } ?? "http://\(lan.bonjour.name).local\(suffix)"
        self.init(bonjour: bonjour, ip: ip)
    }

    /// The address the QR code carries: an IP address works on every device, the Bonjour name only on some.
    public var qrTarget: String? { ip.first ?? bonjour }

    static func sameAddress(_ a: String, _ b: String) -> Bool {
        func trimmed(_ url: String) -> Substring { url.hasSuffix("/") ? url.dropLast() : Substring(url) }
        return trimmed(a).lowercased() == trimmed(b).lowercased()
    }

    static func isIPAddressURL(_ url: String) -> Bool {
        guard let host = URL(string: url)?.host() else { return false }
        return host.split(separator: ".").count == 4 && host.allSatisfy { $0.isNumber || $0 == "." }
    }
}

public enum QRCode {
    /// A QR code for `text`, `scale` pixels per module, black on white.
    public static func image(for text: String, scale: CGFloat = 8) -> CGImage? {
        let filter = CIFilter.qrCodeGenerator()
        filter.message = Data(text.utf8)
        filter.correctionLevel = "M"
        guard let output = filter.outputImage?.transformed(by: CGAffineTransform(scaleX: scale, y: scale)) else { return nil }
        return CIContext(options: [.useSoftwareRenderer: false]).createCGImage(output, from: output.extent)
    }
}
