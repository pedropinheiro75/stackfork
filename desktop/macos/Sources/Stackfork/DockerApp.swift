import AppKit

/// The app that runs Docker on this Mac, to offer it when Docker does not
/// answer. With two of them nobody knows which one is in use, so there is none.
enum DockerApp {
    static let known = ["com.docker.docker", "dev.kdrag0n.MacVirt", "io.rancherdesktop.app"]

    static func installed(_ find: (String) -> URL? = { NSWorkspace.shared.urlForApplication(withBundleIdentifier: $0) }) -> URL? {
        let found = known.compactMap(find)
        return found.count == 1 ? found[0] : nil
    }
}
